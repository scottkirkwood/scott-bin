package main

import (
	"encoding/hex"
	"testing"
	"time"
)

func TestExtractBits(t *testing.T) {
	// Bit extraction test with known values
	val := uint64(0x123456789ABCDEF0)
	// Lower 8 bits (bits 120-127):
	b0 := extractBits(val, 120, 127)
	if b0 != 0xF0 {
		t.Errorf("Expected 0xF0, got 0x%02X", b0)
	}
	// Next 8 bits (bits 112-119):
	b1 := extractBits(val, 112, 119)
	if b1 != 0xDE {
		t.Errorf("Expected 0xDE, got 0x%02X", b1)
	}
}

func TestParseRecord_RealData(t *testing.T) {
	// Real raw packet captured from Scott's Omron BP5360:
	// Slot 0: 645150192c2d741a0000010000010700
	rawHex := "645150192c2d741a0000010000010700"
	rawBytes, err := hex.DecodeString(rawHex)
	if err != nil {
		t.Fatalf("hex decode error: %v", err)
	}

	rec, err := parseRecord(rawBytes)
	if err != nil {
		t.Fatalf("parseRecord failed: %v", err)
	}
	if rec == nil {
		t.Fatalf("Expected non-nil record")
	}

	// 0x64 = 100 decimal + 25 = 125 mmHg systolic
	if rec.Systolic != 125 {
		t.Errorf("Expected Systolic 125, got %d", rec.Systolic)
	}
	// 0x51 = 81 decimal diastolic
	if rec.Diastolic != 81 {
		t.Errorf("Expected Diastolic 81, got %d", rec.Diastolic)
	}
	// 0x50 = 80 decimal pulse
	if rec.Pulse != 80 {
		t.Errorf("Expected Pulse 80, got %d", rec.Pulse)
	}
	if rec.User != 1 {
		t.Errorf("Expected User 1, got %d", rec.User)
	}

	expectedTime := time.Date(2025, 11, 9, 12, 41, 52, 0, time.Local)
	if !rec.Timestamp.Equal(expectedTime) {
		t.Errorf("Expected Timestamp %v, got %v", expectedTime, rec.Timestamp)
	}
}

func TestParseRecord_Empty(t *testing.T) {
	emptyBytes := make([]byte, 16)
	for i := range emptyBytes {
		emptyBytes[i] = 0xFF
	}

	rec, err := parseRecord(emptyBytes)
	if err != nil {
		t.Fatalf("Unexpected error for empty slot: %v", err)
	}
	if rec != nil {
		t.Errorf("Expected nil record for empty slot, got %+v", rec)
	}
}
