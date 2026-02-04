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

	TargetFiles = []string{"234.ads"}

	// 這裡填入目標 ID 的後綴
	TargetIDs = []string{
		"LLBMTPE006517",
		"LLBMTPE006418",
		"LLBMTPE005801",
		"LLBCHKG006415",
		"LLVJTYO006512", // 增加 O/0 容錯
	}

	WorkerPorts = []string{
		"COM12", "COM37", "COM38", "COM39", "COM40",
		"COM41", "COM42", "COM43", "COM44", "COM45", "COM46",
	}
)

func main() {
	fmt.Println("🏭 BeeMaster 模組化產線系統 V2.6 (Dart Protocol Compliant)")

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

	// 2. 啟動工人
	fmt.Println("👷 正在派遣產線工人...")
	for _, port := range WorkerPorts {
		go productionWorker(port, jobQueue, fileMetas)
	}

	// 3. 啟動掃描 (ID 比對)
	go StartIDScanner(TargetIDs, jobQueue)

	fmt.Println("✅ 系統啟動完成 (Ctrl+C 結束)...")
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
			if strings.Contains(name, targetID) {
				isTarget = true

				scanMutex.Lock()
				if _, exists := foundDevices[mac]; !exists {
					foundDevices[mac] = name
					fmt.Printf("\n🎯 [MATCHED] 捕獲目標：%s (ID:%s) | RSSI: %d\n", name, targetID, rssi)
					fmt.Printf("   🚀 派發任務 -> 等待工人接手...\n")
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

			// B. 校驗
			if !VerifyChecksumAndReboot(t, meta, prefix) {
				return false
			}

			t.Disconnect()

			fmt.Printf("%s 🛌 等待設備重啟 (20秒)...\n", prefix)
			time.Sleep(20 * time.Second)

			// C. 比對
			if t.Connect(job.MAC) != nil {
				fmt.Printf("%s ❌ 比對連線失敗\n", prefix)
				return false
			}
			match, _ := PerformFinalDebugCheck(t, meta, prefix)
			if !match {
				job.CurrentOffset = 0
				return false
			}

			var f uint16
			t.SendCmd(0x20, &f, []byte{0xE4, 0x00, 0x01})
			return true
		}()

		if success {
			fmt.Printf("%s 🎉 任務圓滿完成！\n", prefix)
		} else {
			fmt.Printf("%s ♻️ 任務失敗，釋放目標...\n", prefix)
			releaseDevice(job.MAC)
			time.Sleep(2 * time.Second)
		}
	}
}
