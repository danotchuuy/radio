package media

import "testing"

func TestSiteOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://example.test":     "https://example.test",
		"https://example.test/app": "https://example.test",
		"http://localhost:8080":    "http://localhost:8080",
	} {
		got, err := siteOrigin(in)
		if err != nil || got != want {
			t.Errorf("siteOrigin(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := siteOrigin("example.test"); err == nil {
		t.Error("a URL with no scheme was accepted")
	}
}

func TestUploadCORSRules(t *testing.T) {
	r := uploadCORSRules("https://example.test")
	if len(r) != 1 || len(r[0].AllowedOrigins) != 1 || r[0].AllowedOrigins[0] != "https://example.test" {
		t.Fatalf("unexpected origins: %+v", r)
	}
	if len(r[0].AllowedMethods) != 1 || r[0].AllowedMethods[0] != "PUT" {
		t.Fatalf("only PUT should be allowed: %+v", r[0].AllowedMethods)
	}
}
