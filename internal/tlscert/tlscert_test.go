package tlscert

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestEnsure(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	c, err := Ensure(dir, "ade.example.lan", now)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(c.Certificate[0])
	caPEM, _ := os.ReadFile(filepath.Join(dir, CAFile))
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("CA not readable")
	}
	for _, name := range []string{"ade.example.lan", "ws-abc.ade.example.lan"} {
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: pool, CurrentTime: now}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "other.example", Roots: pool, CurrentTime: now}); err == nil {
		t.Error("other host accepted")
	}
	if fi, _ := os.Stat(filepath.Join(dir, keyFile)); fi.Mode().Perm() != 0o600 {
		t.Errorf("key mode %v", fi.Mode())
	}

	// Same host: same certificate; other host or close to expiry: new one from the same CA.
	again, _ := Ensure(dir, "ade.example.lan", now)
	if string(again.Certificate[0]) != string(c.Certificate[0]) {
		t.Error("certificate renewed without reason")
	}
	other, _ := Ensure(dir, "x.example.lan", now)
	if string(other.Certificate[0]) == string(c.Certificate[0]) {
		t.Error("certificate not renewed for another host")
	}
	later, _ := Ensure(dir, "x.example.lan", now.Add(380*24*time.Hour))
	if string(later.Certificate[0]) == string(other.Certificate[0]) {
		t.Error("certificate not renewed before expiry")
	}
	caPEM2, _ := os.ReadFile(filepath.Join(dir, CAFile))
	if string(caPEM2) != string(caPEM) {
		t.Error("CA changed")
	}
}
