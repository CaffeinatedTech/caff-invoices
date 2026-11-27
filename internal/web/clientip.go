package web

// Client IP resolution (F1.8, S8).
//
// This is one small function and it decides whether rate limiting works at all.
// Getting it wrong does not break a page: it makes every request look like it
// came from the proxy's address, so the per-IP limit becomes one global limit and
// an attacker's attempts are counted against the owner.

import (
	"net"
	"net/http"
	"strings"
)

// clientIP returns the address to rate-limit against.
//
// It trusts X-Forwarded-For / X-Real-IP only when the operator has declared there
// is a proxy in front (S8, CAFF_TRUST_PROXY). Without that flag these headers are
// attacker-controlled: anyone can send `X-Forwarded-For: 1.2.3.4` and get a fresh
// rate-limit bucket per request, which turns a lockout into an unlimited
// brute-force window.
//
// With the flag on, the *last* entry is not used either. Coolify/Traefik appends
// the real peer to whatever the client sent, so the list is
// "client-supplied,... , real-peer" and only the entry the proxy added is
// trustworthy. That is the rightmost entry; everything to the left is client
// text and is ignored rather than parsed for a "first plausible" address.
func clientIP(r *http.Request, trustProxy bool) string {
	peer := hostOnly(r.RemoteAddr)
	if !trustProxy {
		return peer
	}

	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		last := strings.TrimSpace(parts[len(parts)-1])
		if ip := net.ParseIP(last); ip != nil {
			return ip.String()
		}
	}
	if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
		if ip := net.ParseIP(real); ip != nil {
			return ip.String()
		}
	}
	return peer
}

// hostOnly strips the port from RemoteAddr. A malformed value is returned as
// given rather than as an empty string: an empty rate-limit key would make every
// malformed request share one bucket, and "" is a worse key than the raw text.
func hostOnly(remoteAddr string) string {
	if remoteAddr == "" {
		return "unknown"
	}
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return host
	}
	return remoteAddr
}
