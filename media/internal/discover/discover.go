package discover

import (
	"context"
	"encoding/hex"
	"net"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type DiscoveredCamera struct {
	IP       string `json:"ip"`
	MAC      string `json:"mac,omitempty"`
	DeviceID string `json:"device_id,omitempty"`
	Vendor   string `json:"vendor"`
	Source   string `json:"source"`
}

var xiaomiOUIs = map[string]bool{
	"28:6C:07": true, "34:80:B3": true, "34:CE:00": true, "64:09:80": true,
	"74:23:44": true, "78:02:F8": true, "78:11:DC": true, "88:C3:97": true,
	"8C:BE:BE": true, "A4:77:33": true, "AC:C1:EE": true, "D4:97:0B": true,
	"EC:D0:9F": true, "F0:B4:29": true, "F4:F5:D8": true, "14:F6:5A": true,
	"18:B4:30": true, "0C:1D:AF": true, "50:EC:50": true, "04:CF:8C": true,
	"58:44:98": true, "78:DF:72": true,
}

var arpLineRe = regexp.MustCompile(`(\d+\.\d+\.\d+\.\d+)\)?\s+(?:at\s+)?([0-9a-fA-F:.\-]{11,17})`)

// ScanLAN performs miio UDP 54321 broadcast discovery + ARP OUI scan.
func ScanLAN(ctx context.Context) []DiscoveredCamera {
	found := make(map[string]DiscoveredCamera)

	// 1. miio UDP 54321 discovery
	hello, _ := hex.DecodeString("21310020" + strings.Repeat("ff", 28))
	conn, err := net.ListenPacket("udp4", ":0")
	if err == nil {
		defer conn.Close()
		for _, target := range broadcastAddrs() {
			_, _ = conn.WriteTo(hello, &net.UDPAddr{IP: net.ParseIP(target), Port: 54321})
		}
		_ = conn.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
		buf := make([]byte, 2048)
		for {
			select {
			case <-ctx.Done():
				break
			default:
			}
			n, addr, err := conn.ReadFrom(buf)
			if err != nil {
				break
			}
			if n >= 32 {
				ip := strings.Split(addr.String(), ":")[0]
				did := hex.EncodeToString(buf[8:12])
				found[ip] = DiscoveredCamera{
					IP:       ip,
					DeviceID: did,
					Vendor:   "Xiaomi/miio",
					Source:   "miio-udp",
				}
			}
		}
	}

	// 2. ARP table OUI scan (skip DNS lookup on macOS/Linux via -n)
	arpArgs := []string{"-n", "-a"}
	if runtime.GOOS == "windows" {
		arpArgs = []string{"-a"}
	}
	if out, err := exec.CommandContext(ctx, "arp", arpArgs...).Output(); err == nil {
		for _, m := range arpLineRe.FindAllStringSubmatch(string(out), -1) {
			ip := m[1]
			mac := normalizeMAC(m[2])
			if len(mac) < 8 {
				continue
			}
			oui := mac[:8]
			if xiaomiOUIs[oui] {
				cam, ok := found[ip]
				if !ok {
					cam = DiscoveredCamera{IP: ip, Vendor: "Xiaomi/IMILAB", Source: "arp-oui"}
				} else {
					cam.Source = "miio+arp"
				}
				cam.MAC = mac
				found[ip] = cam
			}
		}
	}

	res := make([]DiscoveredCamera, 0, len(found))
	for _, c := range found {
		res = append(res, c)
	}
	return res
}

func normalizeMAC(raw string) string {
	raw = strings.ToUpper(strings.ReplaceAll(raw, "-", ":"))
	parts := strings.Split(raw, ":")
	if len(parts) != 6 {
		return raw
	}
	for i, p := range parts {
		if len(p) == 1 {
			parts[i] = "0" + p
		}
	}
	return strings.Join(parts, ":")
}

func broadcastAddrs() []string {
	addrs := []string{"255.255.255.255"}
	ifaces, err := net.InterfaceAddrs()
	if err != nil {
		return addrs
	}
	for _, a := range ifaces {
		ipnet, ok := a.(*net.IPNet)
		if !ok || ipnet.IP.To4() == nil || ipnet.IP.IsLoopback() {
			continue
		}
		ip4 := ipnet.IP.To4()
		mask := ipnet.Mask
		if len(mask) == 4 {
			bcast := net.IPv4(ip4[0]|^mask[0], ip4[1]|^mask[1], ip4[2]|^mask[2], ip4[3]|^mask[3])
			addrs = append(addrs, bcast.String())
		}
	}
	return addrs
}
