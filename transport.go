package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"go.bug.st/serial"
)

type Transporter interface {
	Connect(mac string) error
	Disconnect() error
	SendCmd(target byte, fid *uint16, payload []byte) error
	SendAudioChunk(fid *uint16, offset int, data []byte) error
	ReadResponse(timeout time.Duration) ([]byte, error)
	ResetBuffer()
	WaitForACK(timeout time.Duration) error
}

type SerialAdaptor struct {
	PortName    string
	Port        serial.Port
	internalFid uint16
}

func NewSerialAdaptor(portName string) *SerialAdaptor {
	return &SerialAdaptor{PortName: portName}
}

// Connect: 保持盲發時序
func (s *SerialAdaptor) Connect(mac string) error {
	mode := &serial.Mode{BaudRate: 115200}
	port, err := serial.Open(s.PortName, mode)
	if err != nil {
		return err
	}
	s.Port = port
	s.internalFid = 0

	s.toggleDTR_RTS(100 * time.Millisecond)
	time.Sleep(1 * time.Second)
	s.ResetBuffer()

	s.SendCmd(0x24, nil, []byte{0x83, 0x00})
	time.Sleep(200 * time.Millisecond)

	macBytes, _ := hex.DecodeString(strings.ReplaceAll(mac, ":", ""))
	connPayload := []byte{0x85}
	for i := len(macBytes) - 1; i >= 0; i-- {
		connPayload = append(connPayload, macBytes[i])
	}
	s.SendCmd(0x24, nil, connPayload)
	time.Sleep(4 * time.Second)

	s.toggleDTR_RTS(100 * time.Millisecond)
	time.Sleep(500 * time.Millisecond)

	s.SendCmd(0x21, nil, []byte{0x01})
	time.Sleep(1 * time.Second)

	return nil
}

// SendAudioChunk: 遵照 Dart Protocol (含 DataLen)
func (s *SerialAdaptor) SendAudioChunk(_ *uint16, offset int, data []byte) error {
	// Dart: cmd.add(0xc5); cmd.add(offset...); cmd.add(size...); cmd.addAll(audioData);
	payload := make([]byte, 0, 1+4+2+len(data))

	payload = append(payload, 0xC5) // OpCode

	// Offset (Little Endian)
	payload = append(payload, byte(offset&0xff), byte((offset>>8)&0xff), byte((offset>>16)&0xff), byte((offset>>24)&0xff))

	// Size (Little Endian) - 🔥 必須加回來
	dLen := len(data)
	payload = append(payload, byte(dLen&0xff), byte((dLen>>8)&0xff))

	// Data
	payload = append(payload, data...)

	return s.SendCmd(0x20, nil, payload)
}

func (s *SerialAdaptor) SendCmd(target byte, _ *uint16, payload []byte) error {
	if s.Port == nil {
		return fmt.Errorf("port closed")
	}
	s.internalFid++
	f := s.internalFid
	plLen := len(payload)
	packet := []byte{0x25, target, byte(f & 0xff), byte((f >> 8) & 0xff), 0x00, 0x00, byte(plLen & 0xff), byte((plLen >> 8) & 0xff)}
	packet = append(packet, payload...)
	sum := 0
	for i := 1; i < len(packet); i++ {
		sum += int(packet[i])
	}
	packet = append(packet, byte(sum&0xff))
	_, err := s.Port.Write(packet)
	return err
}

func (s *SerialAdaptor) toggleDTR_RTS(sleepTime time.Duration) {
	if s.Port == nil {
		return
	}
	s.Port.SetDTR(false)
	s.Port.SetRTS(false)
	time.Sleep(sleepTime)
	s.Port.SetDTR(true)
	s.Port.SetRTS(true)
}

func (s *SerialAdaptor) Disconnect() error {
	if s.Port != nil {
		s.Port.Close()
		s.Port = nil
	}
	return nil
}

func (s *SerialAdaptor) ResetBuffer() {
	if s.Port != nil {
		s.Port.ResetInputBuffer()
		s.Port.ResetOutputBuffer()
	}
}

// WaitForACK: 🔥 修正版 - 支援多種 Header (0x23, 0x25, 0x26, 0x27)
func (s *SerialAdaptor) WaitForACK(timeout time.Duration) error {
	if s.Port == nil {
		return fmt.Errorf("port closed")
	}
	buffer := make([]byte, 0, 128)
	temp := make([]byte, 64)
	deadline := time.Now().Add(timeout)

	for time.Now().Before(deadline) {
		s.Port.SetReadTimeout(50 * time.Millisecond)
		n, _ := s.Port.Read(temp)
		if n > 0 {
			buffer = append(buffer, temp[:n]...)

			// 檢查常見的 Response Headers
			// Dart: if (header != 0x23 && header != 0x25 && header != 0x26)
			// 我們也加上 0x27 以防萬一
			if bytes.IndexByte(buffer, 0x27) != -1 ||
				bytes.IndexByte(buffer, 0x25) != -1 ||
				bytes.IndexByte(buffer, 0x26) != -1 ||
				bytes.IndexByte(buffer, 0x23) != -1 {
				return nil // 收到有效回應
			}

			if len(buffer) > 200 {
				buffer = buffer[len(buffer)-20:]
			}
		}
	}
	// 失敗時印出 Hex，方便對照 Dart Log
	hexDump := ""
	if len(buffer) > 0 {
		hexDump = fmt.Sprintf(" (Recv: %X)", buffer)
	}
	return fmt.Errorf("timeout%s", hexDump)
}

func (s *SerialAdaptor) ReadResponse(timeout time.Duration) ([]byte, error) {
	if s.Port == nil {
		return nil, fmt.Errorf("port closed")
	}
	buf := make([]byte, 4096)
	s.Port.SetReadTimeout(timeout)
	n, err := s.Port.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}
