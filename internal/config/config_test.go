package config

import (
	"strings"
	"testing"
)

func TestPublicBaseURL(t *testing.T) {
	c := Default()
	c.PublicURL = ""
	got := c.PublicBaseURL()
	if !strings.HasPrefix(got, "http://") || !strings.Contains(got, ":22555") {
		t.Fatalf("derived base url: %q", got)
	}
	if strings.Contains(got, "127.0.0.1") {
		t.Fatalf("should prefer LAN address for phone QR, got %q", got)
	}
	c.PublicURL = "https://hub.example.com/"
	if got := c.PublicBaseURL(); got != "https://hub.example.com" {
		t.Fatalf("configured base url: %q", got)
	}
}
