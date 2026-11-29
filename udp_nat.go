package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"time"
)

type stunMappedAddr struct {
	IP   string
	Port int
}

// buildSTUNBindingRequest builds a 20-byte RFC 5389 STUN Binding Request.
func buildSTUNBindingRequest(txID [12]byte) []byte {
	pkt := make([]byte, 20)
	binary.BigEndian.PutUint16(pkt[0:2], 0x0001) // Binding Request
	binary.BigEndian.PutUint16(pkt[2:4], 0x0000) // Length 0
	binary.BigEndian.PutUint32(pkt[4:8], 0x2112A442)
	copy(pkt[8:20], txID[:])
	return pkt
}

// parseSTUNMappedAddr extracts XOR-MAPPED-ADDRESS (0x0020) or MAPPED-ADDRESS (0x0001).
func parseSTUNMappedAddr(pkt []byte, txID [12]byte) (stunMappedAddr, bool) {
	if len(pkt) < 20 {
		return stunMappedAddr{}, false
	}
	if binary.BigEndian.Uint16(pkt[0:2]) != 0x0101 { // Binding Success Response
		return stunMappedAddr{}, false
	}
	if binary.BigEndian.Uint32(pkt[4:8]) != 0x2112A442 {
		return stunMappedAddr{}, false
	}
	for i := 0; i < 12; i++ {
		if pkt[8+i] != txID[i] {
			return stunMappedAddr{}, false
		}
	}
	msgLen := int(binary.BigEndian.Uint16(pkt[2:4]))
	end := 20 + msgLen
	if end > len(pkt) {
		end = len(pkt)
	}
	var fallback stunMappedAddr
	hasFallback := false
	for i := 20; i+4 <= end; {
		attrType := binary.BigEndian.Uint16(pkt[i : i+2])
		attrLen := int(binary.BigEndian.Uint16(pkt[i+2 : i+4]))
		i += 4
		if i+attrLen > end {
			break
		}
		val := pkt[i : i+attrLen]
		if attrType == 0x0020 && attrLen >= 8 && val[1] == 0x01 { // IPv4 XOR-MAPPED-ADDRESS
			port := int(binary.BigEndian.Uint16(val[2:4]) ^ 0x2112)
			ip := net.IPv4(val[4]^0x21, val[5]^0x12, val[6]^0xA4, val[7]^0x42).String()
			return stunMappedAddr{IP: ip, Port: port}, true
		}
		if attrType == 0x0001 && attrLen >= 8 && val[1] == 0x01 && !hasFallback { // IPv4 MAPPED-ADDRESS
			port := int(binary.BigEndian.Uint16(val[2:4]))
			ip := net.IPv4(val[4], val[5], val[6], val[7]).String()
			fallback = stunMappedAddr{IP: ip, Port: port}
			hasFallback = true
		}
		pad := (4 - (attrLen % 4)) % 4
		i += attrLen + pad
	}
	return fallback, hasFallback
}

func wrapSocks5UDP(targetIP net.IP, targetPort int, payload []byte) []byte {
	v4 := targetIP.To4()
	pkt := make([]byte, 0, 10+len(payload))
	pkt = append(pkt, 0, 0, 0, 1)
	pkt = append(pkt, v4...)
	pkt = append(pkt, byte(targetPort>>8), byte(targetPort))
	pkt = append(pkt, payload...)
	return pkt
}

func unwrapSocks5UDP(pkt []byte) ([]byte, bool) {
	if len(pkt) < 10 || pkt[0] != 0 || pkt[1] != 0 || pkt[2] != 0 {
		return nil, false
	}
	switch pkt[3] {
	case 1: // IPv4
		if len(pkt) < 10 {
			return nil, false
		}
		return pkt[10:], true
	case 4: // IPv6
		if len(pkt) < 22 {
			return nil, false
		}
		return pkt[22:], true
	case 3: // Domain
		n := int(pkt[4])
		if len(pkt) < 7+n {
			return nil, false
		}
		return pkt[7+n:], true
	default:
		return nil, false
	}
}

// probeSocks5UDPNAT tests real UDP forwarding and NAT mapping behavior through a local SOCKS5 proxy
// using two independent STUN servers on the same local UDP association.
func probeSocks5UDPNAT(ctx context.Context, socksAddr string) (udpOK bool, udpIP string, natType string) {
	if socksAddr == "" {
		return false, "", ""
	}
	pCtx, cancel := context.WithTimeout(ctx, 2600*time.Millisecond)
	defer cancel()

	dialer := &net.Dialer{Timeout: 1200 * time.Millisecond}
	tcpConn, err := dialer.DialContext(pCtx, "tcp", socksAddr)
	if err != nil {
		return false, "", "Blocked"
	}
	defer tcpConn.Close()
	if dl, ok := pCtx.Deadline(); ok {
		_ = tcpConn.SetDeadline(dl)
	}

	// SOCKS5 no-auth greeting
	if _, err := tcpConn.Write([]byte{5, 1, 0}); err != nil {
		return false, "", "Blocked"
	}
	var greet [2]byte
	if _, err := io.ReadFull(tcpConn, greet[:]); err != nil || greet[0] != 5 || greet[1] != 0 {
		return false, "", "Blocked"
	}

	// SOCKS5 UDP ASSOCIATE 0.0.0.0:0
	if _, err := tcpConn.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return false, "", "Blocked"
	}
	var head [4]byte
	if _, err := io.ReadFull(tcpConn, head[:]); err != nil || head[0] != 5 || head[1] != 0 {
		return false, "", "Blocked"
	}
	var relayIP net.IP
	switch head[3] {
	case 1:
		var b [4]byte
		if _, err := io.ReadFull(tcpConn, b[:]); err != nil {
			return false, "", "Blocked"
		}
		relayIP = net.IP(b[:])
	case 4:
		var b [16]byte
		if _, err := io.ReadFull(tcpConn, b[:]); err != nil {
			return false, "", "Blocked"
		}
		relayIP = net.IP(b[:])
	default:
		return false, "", "Blocked"
	}
	var portBuf [2]byte
	if _, err := io.ReadFull(tcpConn, portBuf[:]); err != nil {
		return false, "", "Blocked"
	}
	relayPort := int(binary.BigEndian.Uint16(portBuf[:]))
	if relayIP.IsUnspecified() {
		host, _, _ := net.SplitHostPort(socksAddr)
		if ip := net.ParseIP(host); ip != nil {
			relayIP = ip
		} else {
			relayIP = net.IPv4(127, 0, 0, 1)
		}
	}
	relayAddr := &net.UDPAddr{IP: relayIP, Port: relayPort}

	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return false, "", "Blocked"
	}
	defer udpConn.Close()

	// Two independent public STUN servers to distinguish Cone vs Symmetric NAT.
	targets := []struct {
		ip   net.IP
		port int
	}{
		{net.IPv4(162, 159, 207, 0), 3478}, // Cloudflare STUN #1
		{net.IPv4(162, 159, 208, 0), 3478}, // Cloudflare STUN #2 (different IP)
	}
	var txIDs [2][12]byte
	for i, tgt := range targets {
		_, _ = rand.Read(txIDs[i][:])
		req := buildSTUNBindingRequest(txIDs[i])
		pkt := wrapSocks5UDP(tgt.ip, tgt.port, req)
		_, _ = udpConn.WriteToUDP(pkt, relayAddr)
	}

	var results [2]*stunMappedAddr
	buf := make([]byte, 1500)
	deadline := time.Now().Add(2000 * time.Millisecond)
	if dl, ok := pCtx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	for time.Now().Before(deadline) {
		if results[0] != nil && results[1] != nil {
			break
		}
		_ = udpConn.SetReadDeadline(deadline)
		n, _, err := udpConn.ReadFromUDP(buf)
		if err != nil {
			break
		}
		payload, ok := unwrapSocks5UDP(buf[:n])
		if !ok {
			continue
		}
		for i := range txIDs {
			if results[i] != nil {
				continue
			}
			if mapped, ok := parseSTUNMappedAddr(payload, txIDs[i]); ok {
				cp := mapped
				results[i] = &cp
			}
		}
	}

	switch {
	case results[0] != nil && results[1] != nil:
		if results[0].IP == results[1].IP && results[0].Port == results[1].Port {
			return true, results[0].IP, "Cone"
		}
		return true, results[0].IP, "Symmetric"
	case results[0] != nil:
		return true, results[0].IP, "UDP"
	case results[1] != nil:
		return true, results[1].IP, "UDP"
	default:
		return false, "", "Blocked"
	}
}

func socksAddrFromClash(controller string, cfg clashRuntimeConfig) string {
	port := cfg.MixedPort
	if port <= 0 {
		port = cfg.SocksPort
	}
	if port <= 0 {
		return ""
	}
	host := "127.0.0.1"
	if len(controller) > 0 {
		if idx := len("http://"); len(controller) > idx {
			// reuse net.SplitHostPort when possible
			trimmed := controller
			if trimmed[:7] == "http://" {
				trimmed = trimmed[7:]
			} else if len(trimmed) > 8 && trimmed[:8] == "https://" {
				trimmed = trimmed[8:]
			}
			if h, _, err := net.SplitHostPort(trimmed); err == nil && h != "" {
				host = h
			}
		}
	}
	return fmt.Sprintf("%s:%d", host, port)
}
