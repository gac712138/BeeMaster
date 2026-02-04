package main

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"tinygo.org/x/bluetooth"
)

var (
	adapter       = bluetooth.DefaultAdapter
	foundDevices  = make(map[string]string)
	scanMutex     sync.Mutex
	allJobsDoneWg sync.WaitGroup

	// 🔥 新增：設備進度表
	deviceProgress = make(map[string]bool)
	progressMutex  sync.Mutex

	// 統計數據
	statistics Stats
	statsMutex sync.Mutex

	TargetFiles = []string{"234.ads"}

	TargetIDs = []string{
		"LLBMTPE006517",
		"LLBMTPE006418",
		"LLBMTPE005801",
		"LLBCHKG006415",
		"LLVJTYO006512",
	}

	// 🔥 修改：這裡先宣告為空切片，不要寫死
	WorkerPorts []string
)

const (
	STATUS_SUCCESS = iota
	STATUS_REBURN
	STATUS_RELEASE
)

func main() {
	fmt.Println("==================================================")
	fmt.Println("🏭 BeeMaster V3.5 (Auto-Detect Dongles)")
	fmt.Println("==================================================")

	// 🔥 步驟 0: 動態掃描 Dongle
	// 程式啟動時，先去調用 serch_COM (com_scanner.go)
	WorkerPorts = FindDonglePorts()

	// 安全檢查：如果沒插 Dongle，就不要往下跑了
	if len(WorkerPorts) == 0 {
		fmt.Println("❌ 錯誤：未偵測到任何 Silicon Labs Dongle！請檢查 USB 連線。")
		fmt.Println("按 Enter 離開...")
		fmt.Scanln()
		return
	}
	fmt.Println("--------------------------------------------------")

	// 1. 解析檔案
	fileMetas := make(map[string]FileMeta)
	for _, fname := range TargetFiles {
		meta := ParseADSFile(fname)
		if meta.SizeKB == 0 {
			fmt.Printf("❌ 解析失敗: %s\n", fname)
		}
		fileMetas[fname] = meta
	}

	jobQueue := make(chan Job, 100)
	if err := adapter.Enable(); err != nil {
		fmt.Printf("❌ 藍牙啟用失敗: %v\n", err)
		return
	}

	fmt.Println("👷 正在派遣產線工人 (Workers Ready)...")
	// 這裡會使用剛剛動態抓到的 WorkerPorts
	for _, port := range WorkerPorts {
		go productionWorker(port, jobQueue, fileMetas)
	}

	go StartIDScanner(TargetIDs, jobQueue)

	fmt.Println("✅ 系統啟動完成 (Ctrl+C 結束)...")
	select {}
}

func releaseDevice(mac string) {
	scanMutex.Lock()
	delete(foundDevices, mac)
	scanMutex.Unlock()
}

func markDeviceBurned(mac string) {
	progressMutex.Lock()
	deviceProgress[mac] = true
	progressMutex.Unlock()
}

func isDeviceBurned(mac string) bool {
	progressMutex.Lock()
	defer progressMutex.Unlock()
	return deviceProgress[mac]
}

func clearDeviceProgress(mac string) {
	progressMutex.Lock()
	delete(deviceProgress, mac)
	progressMutex.Unlock()
}

func updateStats(success bool) {
	statsMutex.Lock()
	defer statsMutex.Unlock()

	if success {
		statistics.TotalSuccess++
	} else {
		statistics.TotalFailed++
	}
	fmt.Printf("\n📊 [統計] 成功: %d | 失敗/重試: %d | 總計: %d\n\n",
		statistics.TotalSuccess,
		statistics.TotalFailed,
		statistics.TotalSuccess+statistics.TotalFailed)
}

func StartIDScanner(targets []string, queue chan Job) {
	fmt.Println("📡 [Scanner] 啟動 ID 比對掃描...")
	seenLog := make(map[string]bool)

	adapter.Scan(func(adapter *bluetooth.Adapter, result bluetooth.ScanResult) {
		name := result.LocalName()
		mac := result.Address.String()
		rssi := result.RSSI

		if name == "" {
			return
		}

		isTarget := false
		for _, targetID := range targets {
			if strings.Contains(name, targetID) {
				isTarget = true

				scanMutex.Lock()
				if _, exists := foundDevices[mac]; !exists {
					foundDevices[mac] = name

					skipBurn := isDeviceBurned(mac)
					tag := "NEW"
					if skipBurn {
						tag = "RESUME"
					}

					fmt.Printf("\n🎯 [MATCHED] 捕獲目標：%s (ID:%s) | Mode: %s | RSSI: %d\n", name, targetID, tag, rssi)
					fmt.Printf("   🚀 派發任務 -> 佇列中...\n")

					queue <- Job{
						Name:          name,
						MAC:           mac,
						CurrentOffset: 0,
						SkipBurn:      skipBurn,
					}
				}
				scanMutex.Unlock()
				break
			}
		}

		if !isTarget && !seenLog[mac] {
			seenLog[mac] = true
		}
	})
}

func productionWorker(port string, jobs chan Job, metas map[string]FileMeta) {
	fmt.Printf("   🤖 工人 %s 就緒\n", port)
	for job := range jobs {
		prefix := fmt.Sprintf("[%s|%s]", port, job.Name)
		var meta FileMeta
		if len(TargetFiles) > 0 {
			meta = metas[TargetFiles[0]]
		}

		t := NewSerialAdaptor(port)

		for {
			status := func() int {
				defer t.Disconnect()

				if !job.SkipBurn {
					if !PerformFlash(t, job.MAC, meta, prefix, &job.CurrentOffset) {
						fmt.Printf("%s ❌ 燒錄失敗 (Write Fail) -> 釋放\n", prefix)
						return STATUS_RELEASE
					}

					if !VerifyChecksumAndReboot(t, meta, prefix) {
						fmt.Printf("%s ❌ 寫入驗證失敗 (Checksum Fail) -> 釋放\n", prefix)
						return STATUS_RELEASE
					}

					markDeviceBurned(job.MAC)

					t.Disconnect()
					fmt.Printf("%s 🛌 設備重啟中，等待 10 秒...\n", prefix)
					time.Sleep(10 * time.Second)

				} else {
					fmt.Printf("%s ⏩ 檢測到已完成燒錄，跳過寫入步驟，直接進入驗證...\n", prefix)
				}

				if err := t.Connect(job.MAC); err != nil {
					fmt.Printf("%s ❌ 比對連線失敗 (Connect Fail) -> 釋放\n", prefix)
					return STATUS_RELEASE
				}

				match, err := PerformFinalDebugCheck(t, meta, prefix)

				if err != nil {
					fmt.Printf("%s ❌ 讀取失敗 (Read Error) -> 釋放 (下次繼續驗證)\n", prefix)
					return STATUS_RELEASE
				}

				if !match {
					fmt.Printf("%s ⚠️ 比對不符 (Mismatch) -> 清除紀錄，原地重燒\n", prefix)
					clearDeviceProgress(job.MAC)
					job.SkipBurn = false
					return STATUS_REBURN
				}

				var f uint16
				t.SendCmd(0x20, &f, []byte{0xE4, 0x00, 0x01})

				clearDeviceProgress(job.MAC)
				return STATUS_SUCCESS
			}()

			if status == STATUS_SUCCESS {
				fmt.Printf("%s 🎉 任務圓滿完成！\n", prefix)
				updateStats(true)
				break

			} else if status == STATUS_REBURN {
				fmt.Printf("%s 🔄 執行原地重燒...\n", prefix)
				job.CurrentOffset = 0
				time.Sleep(2 * time.Second)
				continue

			} else {
				fmt.Printf("%s ♻️ 異常釋放，等待重新掃描...\n", prefix)
				releaseDevice(job.MAC)
				updateStats(false)
				time.Sleep(2 * time.Second)
				break
			}
		}
	}
}
