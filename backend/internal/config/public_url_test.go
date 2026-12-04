package config

import "testing"

// TestNormalizePublicURL: a mesma normalização do endereço que o app guarda.
func TestNormalizePublicURL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"  ", ""},
		{"https://api.example.com", "https://api.example.com"},
		{"HTTPS://API.Example.COM/", "https://api.example.com"},
		{"https://api.example.com:443", "https://api.example.com"},
		{"http://localhost:80", "http://localhost"},
		{"http://10.0.2.2:8080", "http://10.0.2.2:8080"},
		{"https://example.com/papo/api/", "https://example.com/papo/api"},
		{"https://[::1]:8443", "https://[::1]:8443"},
		{" https://api.example.com ", "https://api.example.com"},
	} {
		got, err := NormalizePublicURL(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("NormalizePublicURL(%q) = %q, %v; quer %q", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{
		"api.example.com",
		"ftp://api.example.com",
		"https://user:pass@api.example.com",
		"https://api.example.com/?x=1",
		"https://api.example.com/#a",
		"https://api.example.com:0",
		"https://api.example.com:70000",
		"https://api.example.com:",
		"https://-api.example.com",
		"https://api..example.com",
		"https://api_example.com",
		"https://api.example.com/a//b",
		"https://api.example.com/a b",
		"https://[::1",
		"https://[zz]",
	} {
		if got, err := NormalizePublicURL(in); err == nil {
			t.Errorf("NormalizePublicURL(%q) = %q; quer erro", in, got)
		}
	}
}
