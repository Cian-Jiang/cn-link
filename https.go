package main

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/netip"
	"time"
)

// The public mapping targets only the TLS listener. The plain HTTP readiness
// endpoint stays on container loopback and never accepts public connections.
func publicHTTPS(ip, port string, app http.Handler) error {
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is4() || !publicIP(addr) {
		return fmt.Errorf("后台公网 IPv4 地址无效")
	}
	cert, err := tls.LoadX509KeyPair("/run/cn-link-tls/server.crt", "/run/cn-link-tls/server.key")
	if err != nil {
		return err
	}
	if err = cert.Leaf.VerifyHostname(ip); err != nil {
		return err
	}
	srv := http.Server{
		Addr:              ":8443",
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}},
		Handler:           publicAdmin(ip, port, app),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
	}
	return srv.ListenAndServeTLS("", "")
}

func publicAdmin(ip, port string, app http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != ip+":"+port && !(port == "443" && r.Host == ip) {
			http.Error(w, "Wrong host", http.StatusMisdirectedRequest)
			return
		}
		if r.URL.Path == "/ready" {
			http.NotFound(w, r)
			return
		}
		app.ServeHTTP(w, r)
	})
}
