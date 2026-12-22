package main

// Reverse proxies whose X-Forwarded-For Main believes. A proxy on the same
// computer is always trusted. In a container it is seen as the gateway of
// the container's network, so ORBITA_TRUSTED_PROXIES lists others: addresses,
// networks (10.0.0.0/8) and the word "gateway".

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/netip"
	"os"
	"strings"
)

// trustedProxies is set once, before Main starts to serve.
var trustedProxies []netip.Prefix

func trustedProxy(addr string) bool {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return true
	}
	for _, p := range trustedProxies {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func trustProxies(list string) error {
	var out []netip.Prefix
	for _, s := range strings.FieldsFunc(list, func(c rune) bool { return c == ',' || c == ' ' }) {
		if s == "gateway" {
			ip, err := containerGateway()
			if err != nil {
				// Only the addresses of visitors suffer: Main must start.
				log.Printf("ORBITA_TRUSTED_PROXIES: gateway: %v", err)
				continue
			}
			out = append(out, netip.PrefixFrom(ip, 32))
			continue
		}
		if ip, err := netip.ParseAddr(s); err == nil {
			ip = ip.Unmap()
			out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return fmt.Errorf("ORBITA_TRUSTED_PROXIES: %q is not an address, a network or \"gateway\"", s)
		}
		out = append(out, p.Masked())
	}
	trustedProxies = out
	return nil
}

func containerGateway() (netip.Addr, error) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return netip.Addr{}, err
	}
	defer f.Close()
	return defaultGateway(f)
}

// defaultGateway reads the IPv4 default route from /proc/net/route, where
// addresses are little-endian hexadecimal numbers.
func defaultGateway(r io.Reader) (netip.Addr, error) {
	for sc := bufio.NewScanner(r); sc.Scan(); {
		f := strings.Fields(sc.Text())
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		b, err := hex.DecodeString(f[2])
		if err != nil || len(b) != 4 {
			continue
		}
		var ip [4]byte
		binary.LittleEndian.PutUint32(ip[:], binary.BigEndian.Uint32(b))
		return netip.AddrFrom4(ip), nil
	}
	return netip.Addr{}, errors.New("no default route")
}
