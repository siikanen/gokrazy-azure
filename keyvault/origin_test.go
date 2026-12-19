package keyvault

import "testing"

func TestSameOrigin(t *testing.T) {
	base := "https://v.vault.azure.net"
	for _, tc := range []struct {
		link string
		want bool
	}{
		{"https://v.vault.azure.net/keys/x", true},
		{"https://v.vault.azure.net:443/keys/x", true},
		{"https://V.Vault.Azure.Net/keys/x", true},
		{"https://v.vault.azure.net:8443/x", false},
		{"https://evil.example/x", false},
		{"http://v.vault.azure.net/x", false},
		{"https://v.vault.azure.net.evil.example/x", false},
		{"https://v.vault.azure.net@evil.example/x", false},
		{"/keys/x", false},
		{"::not a url", false},
	} {
		if got := sameOrigin(base, tc.link); got != tc.want {
			t.Errorf("sameOrigin(%q, %q) = %v, want %v", base, tc.link, got, tc.want)
		}
	}
	if !sameOrigin("http://127.0.0.1:8080", "http://127.0.0.1:8080/keys/x") {
		t.Error("http with the same explicit port is refused")
	}
	if !sameOrigin("http://h", "http://h:80/keys/x") {
		t.Error("http's default port spelled out is refused")
	}
}
