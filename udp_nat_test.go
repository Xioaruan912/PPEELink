package main

import (
	"encoding/binary"
	"testing"
)

func TestParseSTUNMappedAddrXOR(t *testing.T) {
	var txID [12]byte
	for i := range txID {
		txID[i] = byte(i + 1)
	}
	// Construct Binding Success Response with XOR-MAPPED-ADDRESS for 179.255.148.213:53846
	pkt := make([]byte, 32)
	binary.BigEndian.PutUint16(pkt[0:2], 0x0101)
	binary.BigEndian.PutUint16(pkt[2:4], 12)
	binary.BigEndian.PutUint32(pkt[4:8], 0x2112A442)
	copy(pkt[8:20], txID[:])
	binary.BigEndian.PutUint16(pkt[20:22], 0x0020)
	binary.BigEndian.PutUint16(pkt[22:24], 8)
	pkt[25] = 0x01 // IPv4
	binary.BigEndian.PutUint16(pkt[26:28], 53846^0x2112)
	pkt[28] = 179 ^ 0x21
	pkt[29] = 255 ^ 0x12
	pkt[30] = 148 ^ 0xA4
	pkt[31] = 213 ^ 0x42

	got, ok := parseSTUNMappedAddr(pkt, txID)
	if !ok {
		t.Fatal("expected valid STUN XOR-MAPPED-ADDRESS")
	}
	if got.IP != "179.255.148.213" || got.Port != 53846 {
		t.Fatalf("got %+v, want 179.255.148.213:53846", got)
	}
}
