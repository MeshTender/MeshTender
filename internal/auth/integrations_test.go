package auth

import (
	"strings"
	"testing"
)

func TestValidIntegrationURL(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]bool{
		"https://meshcoord.example/oauth/callback": true,
		"https://meshcoord.example:8443/cb?x=1":    true,
		"http://localhost:3000/cb":                 true,
		"http://127.0.0.1/cb":                      true,
		"http://[::1]:8080/cb":                     true,
		"http://meshcoord.example/cb":              false, // plain http off the developer's machine
		"http://localhost.evil.example/cb":         false,
		"https://meshcoord.example/cb#frag":        false, // RFC 6749 §3.1.2
		"https://user:pw@meshcoord.example/cb":     false,
		"https:///cb":                              false,
		"/oauth/callback":                          false,
		"javascript:alert(1)":                      false,
		"meshcoord.example/cb":                     false,
		"":                                         false,
		"https://x.example/" + strings.Repeat("a", maxIntegrationURL): false,
	} {
		if got := validIntegrationURL(s); got != want {
			t.Errorf("validIntegrationURL(%q) = %v, want %v", s, got, want)
		}
	}
}
