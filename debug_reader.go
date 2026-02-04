package main

import (
	"bytes"
	"fmt"
	"os"
	"text/tabwriter"
	"time"
)

// PerformFinalDebugCheck 執行最終的一致性比對
func PerformFinalDebugCheck(t Transporter, meta FileMeta, prefix string) (bool, error) {
	fmt.Printf("%s ⚖️  === 啟動語音一致性比對 ===\n", prefix)

	// 1. 顯示本地檔案資訊
	if len(meta.RawData) < 606 {
		return false, fmt.Errorf("本地檔案資料不足 (<606 bytes)")
	}
	_, localTracks := parseHeaderBytes(meta.RawData[:606], "Local ADS", prefix)

	// 2. 讀取設備資訊
	fmt.Printf("%s ⏳ 正在從設備讀取資料 (過濾雜訊中)...", prefix)

	t.ResetBuffer()
	var f uint16 = 0
	// 發送讀取 Header 指令 (0xC6)
	readCmd := []byte{0xC6, 0x00, 0x00, 0x00, 0x00, 0x5E, 0x02}

	if err := t.SendCmd(0x20, &f, readCmd); err != nil {
		fmt.Printf("\n")
		return false, fmt.Errorf("發送讀取指令失敗: %v", err)
	}

	// 等待回應 (使用濾波器)
	deviceTracks := performFilteredReadModular(t, prefix)
	fmt.Printf("\n") // 換行

	if deviceTracks == nil {
		fmt.Printf("%s ❌ 讀取設備失敗 (Timeout 或 格式錯誤)\n", prefix)
		return false, fmt.Errorf("無法讀取設備")
	}

	// 3. 執行比對
	match := performComparisonModular(localTracks, deviceTracks, prefix)
	return match, nil
}

// performComparisonModular 產生比對表格
func performComparisonModular(local, device map[int]TrackInfo, prefix string) bool {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintf(w, "%s No.\tLocal ID\tDev ID\tSize (L/D)\tResult\n", prefix)

	allMatch := true
	maxCheck := 50
	lastValid := 10

	for i := 1; i <= maxCheck; i++ {
		l := local[i]
		d := device[i]
		if l.ID != 0 || l.Size != 0 || d.ID != 0 || d.Size != 0 {
			lastValid = i
		}
	}

	for i := 1; i <= lastValid; i++ {
		l := local[i]
		d := device[i]

		status := "✅ Match"
		lid, lsize := l.ID, l.Size
		did, dsize := d.ID, d.Size

		isLocalEmpty := (lid == 0 && lsize == 0)
		isDevEmpty := (did == 0 && dsize == 0)

		if isLocalEmpty && isDevEmpty {
			status = "🔹 Empty"
		} else if lid != did {
			status = "❌ ID Mismatch"
			allMatch = false
		} else if lsize != dsize {
			status = "❌ Size Mismatch"
			allMatch = false
		}

		fmt.Fprintf(w, "%s %d\t%d\t%d\t%d / %d\t%s\n", prefix, i, lid, did, lsize, dsize, status)
	}
	w.Flush()

	if allMatch {
		fmt.Printf("%s 🎉 比對成功！內容一致。\n", prefix)
	} else {
		fmt.Printf("%s ⚠️ 比對失敗！請檢查上述表格。\n", prefix)
	}

	return allMatch
}

// performFilteredReadModular 負責撈取資料並解析 (雜訊過濾版)
func performFilteredReadModular(t Transporter, prefix string) map[int]TrackInfo {
	// 使用動態 Buffer 來累積資料
	processingBuffer := make([]byte, 0, 4096)

	// 設定超時
	endTime := time.Now().Add(8 * time.Second)

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	// 定義 Magic Code
	magicCode := []byte{0x27, 0x9D}
	neededSize := 606 // Header 固定大小

	for time.Now().Before(endTime) {
		select {
		case <-ticker.C:
			fmt.Print(".") // 進度點
		default:
		}

		// 每次讀取一小塊
		chunk, err := t.ReadResponse(100 * time.Millisecond)
		if err == nil && len(chunk) > 0 {
			processingBuffer = append(processingBuffer, chunk...)

			// === 核心過濾邏輯 ===

			// 1. 搜尋 Magic Code
			idx := bytes.Index(processingBuffer, magicCode)

			if idx != -1 {
				// 找到了 Magic Code！
				// 檢查剩餘長度是否足夠解析
				if len(processingBuffer) >= idx+neededSize {
					// 長度足夠，提取 Header
					headerData := processingBuffer[idx : idx+neededSize]

					// 這裡可以加一個簡單的 Checksum 檢查 (參考 Dart)
					// 但為了容錯，我們直接解析
					_, tracks := parseHeaderBytes(headerData, "Device ADS", prefix)
					return tracks
				}
				// 長度還不夠，繼續讀取，但可以丟棄 Magic Code 之前的垃圾資料
				if idx > 0 {
					processingBuffer = processingBuffer[idx:]
				}
			} else {
				// 沒找到 Magic Code
				// 為了防止 Buffer 無限膨脹，如果累積太多且沒找到頭，保留最後幾個 byte (避免切斷 Magic Code)，其餘丟棄
				if len(processingBuffer) > 2048 {
					// 保留最後 10 bytes，以防 [0x27] 在倒數第二個位置，[0x9D] 在下一次讀取進來
					keepSize := 10
					if len(processingBuffer) > keepSize {
						processingBuffer = processingBuffer[len(processingBuffer)-keepSize:]
					}
				}
			}
		}
	}
	return nil
}
