package main

import "testing"

// REQ-0035 review P3-12: a listen address beyond loopback gets a warning.
func TestReviewP312PlainHTTPWarning(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:8000", "localhost:8000", "[::1]:8000"} {
		if msg := plainHTTPWarning(addr); msg != "" {
			t.Errorf("%s warned: %s", addr, msg)
		}
	}
	for _, addr := range []string{"0.0.0.0:8000", ":8000", "192.168.1.10:8000"} {
		if plainHTTPWarning(addr) == "" {
			t.Errorf("%s did not warn", addr)
		}
	}
}
