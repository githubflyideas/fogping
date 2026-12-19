package main

import "testing"

func TestStripIPv4Header(t *testing.T) {
	if _, ok := stripIPv4Header(make([]byte, 19)); ok {
		t.Error("accepted packet shorter than 20 bytes")
	}
	// IHL = 0 (0 bytes) and IHL = 4 (16 bytes) are invalid IPv4 header lengths.
	for _, ihl := range []byte{0, 4} {
		pkt := make([]byte, 32)
		pkt[0] = 0x40 | ihl
		if _, ok := stripIPv4Header(pkt); ok {
			t.Errorf("accepted invalid IHL=%d", ihl)
		}
	}
	// Exact header length with zero payload bytes must be rejected.
	empty := make([]byte, 20)
	empty[0] = 0x45
	if _, ok := stripIPv4Header(empty); ok {
		t.Error("accepted packet with zero payload after IPv4 header")
	}
	// Standard 20-byte header and 24-byte header with options.
	std := make([]byte, 28)
	std[0] = 0x45
	std[20] = 0xAA
	payload, ok := stripIPv4Header(std)
	if !ok || len(payload) != 8 || payload[0] != 0xAA {
		t.Fatalf("standard 20-byte header: ok=%v len=%d", ok, len(payload))
	}
	opts := make([]byte, 30)
	opts[0] = 0x46 // 24 bytes
	opts[24] = 0xBB
	payload, ok = stripIPv4Header(opts)
	if !ok || len(payload) != 6 || payload[0] != 0xBB {
		t.Fatalf("24-byte header with options: ok=%v len=%d", ok, len(payload))
	}
}
