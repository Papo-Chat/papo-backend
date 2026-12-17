package services

import (
	"net/url"
	"testing"
)

func TestDeclaredSiteIcon(t *testing.T) {
	page, _ := url.Parse("https://example.org/news/page")
	for _, tc := range []struct{ html, want string }{
		{`<link rel="shortcut ICON" href="../icon.png#v1">`, "https://example.org/icon.png"},
		{`<link rel="icon" href="/a.ico"><link rel="apple-touch-icon" href="pic.png">`, "https://example.org/news/pic.png"},
		{`<link rel="icon" href="//other.example/icon.png">`, ""},
		{`<link rel="icon" href="https://example.org:8040/icon.png">`, ""},
		{`<link rel="icon" href="http://example.org/icon.png">`, ""},
		{`<link rel="icon" href="https://user@example.org/icon.png">`, ""},
		{`<link rel="icon" href="data:image/png,abc">`, ""},
		{`<link rel="icon" type="image/svg+xml" href="/icon">`, ""},
		{`<link rel="preload" href="/image.png">`, ""},
		{`<body><link rel="icon" href="/image.png">`, ""},
		{`<title>No icon</title>`, ""},
	} {
		if got := parseOpenGraph([]byte(tc.html), page).iconURL; got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.html, got, tc.want)
		}
	}
}
