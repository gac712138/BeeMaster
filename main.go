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

	// 請確認這是你要燒錄的正確檔案
	TargetFiles = []string{"123.ads"}

	// 目標 ID 清單
	TargetIDs = []string{
		"LLBMTPE006517",
		"LLBMTPE006418",
		"LLBMTPE005801",
		"LLBCHKG006415",
		"LLVJTY0006512",
		"LLVJTYO006512", // 容錯 O/0
	}

	WorkerPorts = []string{
		"COM12", "COM37", "COM38", "COM39", "COM40",
		"COM41", "COM42", "COM43", "COM44", "COM45", "COM46",
	}
)

func main() {
	// 🔥 正式更名為 BeeMaster V3.0
	fmt.Println("==================================================")
	fmt.Println("🏭 BeeMaster 產線燒錄系統 V3.0 (Stable Release)")
	fmt.Println("   - Protocol: Dart Standard (192 bytes/pkt)")
	fmt.Println("   - Audio: +0x80 Encoded")
	fmt.Println("   - Mode: ID Match Targeting")
	fmt.Println("==================================================")

	// 1. 解析檔案
	fileMetas := make(map[string]FileMeta)
	for _, fname := range TargetFiles {
		meta := ParseADSFile(fname)
		if meta.SizeKB == 0 {
			fmt.Printf("❌ 解析失敗或是空檔案: %s\n", fname)
		}
		fileMetas[fname] = meta
	}

	jobQueue := make(chan Job, 100)
	if err := adapter.Enable(); err != nil {
		fmt.Printf("❌ 藍牙啟用失敗: %v\n", err)
		return
	}

	// 2. 啟動工人
	fmt.Println("👷 正在派遣產線工人 (Workers Ready)...")
	for _, port := range WorkerPorts {
		go productionWorker(port, jobQueue, fileMetas)
	}

	// 3. 啟動掃描
	go StartIDScanner(TargetIDs, jobQueue)

	fmt.Println("✅ 系統啟動完成 (按 Ctrl+C 結束)...")
	select {}
}

func releaseDevice(mac string) {
	scanMutex.Lock()
	delete(foundDevices, mac)
	scanMutex.Unlock()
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
			// 只要名稱包含目標 ID 就算選中
			if strings.Contains(name, targetID) {
				isTarget = true

				scanMutex.Lock()
				if _, exists := foundDevices[mac]; !exists {
					foundDevices[mac] = name
					fmt.Printf("\n🎯 [MATCHED] 捕獲目標：%s (ID:%s) | RSSI: %d\n", name, targetID, rssi)
					fmt.Printf("   🚀 派發任務 -> 佇列中...\n")
					queue <- Job{Name: name, MAC: mac, CurrentOffset: 0}
				}
				scanMutex.Unlock()
				break
			}
		}

		if !isTarget && !seenLog[mac] {
			seenLog[mac] = true
			// fmt.Printf("   🔍 [Skip] %-25s | RSSI: %d\n", name, rssi)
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

		success := func() bool {
			defer t.Disconnect()

			// A. 燒錄
			if !PerformFlash(t, job.MAC, meta, prefix, &job.CurrentOffset) {
				return false
			}

			// B. 校驗 (Verify & Reboot)
			if !VerifyChecksumAndReboot(t, meta, prefix) {
				return false
			}

			t.Disconnect()

			// 等待設備重啟 (20秒) - 確保設備完全開機
			fmt.Printf("%s 🛌 設備重啟中，等待 20 秒...\n", prefix)
			time.Sleep(20 * time.Second)

			// C. 比對 (Final Check)
			if t.Connect(job.MAC) != nil {
				fmt.Printf("%s ❌ 比對連線失敗 (設備可能未開機)\n", prefix)
				return false
			}
			match, _ := PerformFinalDebugCheck(t, meta, prefix)
			if !match {
				job.CurrentOffset = 0
				return false
			}

			// D. 最終重啟 (離開 Engineering Mode)
			var f uint16
			t.SendCmd(0x20, &f, []byte{0xE4, 0x00, 0x01})
			return true
		}()

		if success {
			fmt.Printf("%s 🎉 任務圓滿完成！\n", prefix)
		} else {
			fmt.Printf("%s ♻️ 任務失敗，釋放目標，等待重新掃描...\n", prefix)
			releaseDevice(job.MAC)
			time.Sleep(2 * time.Second)
		}
	}
}
