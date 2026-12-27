package main

import (
	"net"
	"strings"
)

// plainHTTPWarning warns when the server listens beyond this machine
// (REQ-0035 review P3-12): aasd serves plain HTTP, so passwords, session
// cookies and API keys would cross the network unencrypted.
func plainHTTPWarning(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return ""
	}
	return "aasd: WARNING: listening on " + addr + " over plain HTTP; passwords, session cookies and API keys cross the network unencrypted. Put a TLS proxy in front, or listen on 127.0.0.1."
}
