package geoip

import (
	"testing"
	"time"
)

func TestGetLocationOfflineOnlyWithoutExternalFallback(t *testing.T) {
	mu.Lock()
	oldReader := geoIP
	oldAvailable := available
	geoIP = nil
	available = false
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		geoIP = oldReader
		available = oldAvailable
		mu.Unlock()
	})

	if loc, err := GetLocation("invalid-ip"); err != nil || loc != "Unknown" {
		t.Fatalf("invalid IP: got (%q, %v), want (Unknown, nil)", loc, err)
	}
	for _, ip := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "::1"} {
		if loc, err := GetLocation(ip); err != nil || loc != "内网/私有地址" {
			t.Fatalf("private IP %s: got (%q, %v), want (内网/私有地址, nil)", ip, loc, err)
		}
	}

	// Without local GeoLite2/ip2region data, GetLocation must fail locally
	// instead of making an outbound request to any external GeoIP service.
	start := time.Now()
	loc, err := GetLocation("8.8.8.8")
	if err == nil || loc != "" {
		t.Fatalf("expected offline unavailable error without external fallback, got (%q, %v)", loc, err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("offline lookup took %v, possible unexpected outbound call", elapsed)
	}
}

func TestFormatCNRegionAndISOCodeToFlag(t *testing.T) {
	if got := formatCNRegion("湖北省", "武汉市"); got != "湖北武汉" {
		t.Fatalf("formatCNRegion = %q, want 湖北武汉", got)
	}
	if got := formatCNRegion("北京市", "北京市"); got != "北京" {
		t.Fatalf("formatCNRegion municipality = %q, want 北京", got)
	}
	if got := ISOCodeToFlag("cn"); got != "🇨🇳" {
		t.Fatalf("ISOCodeToFlag = %q, want 🇨🇳", got)
	}
}
