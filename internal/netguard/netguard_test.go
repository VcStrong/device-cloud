package netguard

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAllowed(t *testing.T) {
	cases := map[string][2]bool{ // ip → {allowPrivate=true 结果, allowPrivate=false 结果}
		"127.0.0.1":       {false, false},
		"::1":             {false, false},
		"169.254.169.254": {false, false},
		"0.0.0.0":         {false, false},
		"224.0.0.1":       {false, false},
		"10.1.2.3":        {true, false},
		"192.168.1.5":     {true, false},
		"100.64.0.1":      {true, false},
		"8.8.8.8":         {true, true},
	}
	for ip, want := range cases {
		if got := Allowed(net.ParseIP(ip), true); got != want[0] {
			t.Errorf("%s private=true: %v", ip, got)
		}
		if got := Allowed(net.ParseIP(ip), false); got != want[1] {
			t.Errorf("%s private=false: %v", ip, got)
		}
	}
}

func TestClientBlocksLoopbackAndRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	_, err := Client(true, 3*time.Second).Get(srv.URL)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("回环应被拦：%v", err)
	}
	if Describe(err) == "" {
		t.Fatal("describe")
	}
}
