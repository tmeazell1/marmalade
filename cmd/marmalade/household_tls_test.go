package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

func TestPublishedHouseholdRequiresTLS(t *testing.T) {
	for _, flags := range [][]string{
		{"--household-loopback", "--public-origin", "https://chat.example.test"},
		{"--household-loopback", "--tls-cert", "cert.pem"},
		{"--tls-cert", "cert.pem", "--tls-key", "key.pem"},
	} {
		code := runIO(context.Background(), append([]string{"serve"}, flags...), strings.NewReader(""), io.Discard, io.Discard)
		if code != 2 {
			t.Errorf("serve %v exited %d, want 2", flags, code)
		}
	}
}

func TestPublishedHouseholdServesPinnedTLS(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, roots := writeListenerCertificate(t, dir)
	service := config.Service{URL: "http://127.0.0.1:1", APIKey: "fake-key", Username: "fake-user", Password: "fake-password"}
	cfg := config.Config{
		Sonarr: service, Radarr: service, Prowlarr: service, Jellyfin: service,
		SABnzbd: service, QBittorrent: service, OpenAIKey: "fake-key", OpenAIMonthlyBudgetUSD: 1,
	}
	reservation, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reservation.Addr().(*net.TCPAddr).Port
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	o := options{port: port, statePath: filepath.Join(dir, "state.sqlite"), budgetPath: filepath.Join(dir, "budget.sqlite"),
		householdLoopback: true, disableLiveSeries: true, publicOrigin: "https://chat.example.test", tlsCert: certPath, tlsKey: keyPath}
	go func() {
		done <- runChat(ctx, "serve", cfg, httpclient.New(nil), o, strings.NewReader(""), io.Discard, io.Discard)
	}()
	defer func() {
		cancel()
		if code := <-done; code != 0 {
			t.Errorf("household server exited %d", code)
		}
	}()
	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "marmalade.internal"},
	}}
	address := "127.0.0.1:" + strconv.Itoa(port)
	get := func(scheme string) (int, error) {
		req, err := http.NewRequest(http.MethodGet, scheme+"://"+address+"/family", nil)
		if err != nil {
			return 0, err
		}
		req.Host = "chat.example.test"
		req.Header.Set("X-Marmalade-Client-IP", "192.0.2.1")
		response, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		_ = response.Body.Close()
		return response.StatusCode, nil
	}
	var status int
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline) && status != http.StatusOK; {
		if status, err = get("https"); err != nil {
			time.Sleep(25 * time.Millisecond)
		}
	}
	if status != http.StatusOK {
		t.Fatalf("sign-in page over TLS: status=%d err=%v", status, err)
	}
	if status, err := get("http"); err != nil || status != http.StatusBadRequest {
		t.Fatalf("plain HTTP was served: status=%d err=%v", status, err)
	}
}

func writeListenerCertificate(t *testing.T, dir string) (certPath, keyPath string, roots *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "marmalade.internal"},
		DNSNames: []string{"marmalade.internal"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath = filepath.Join(dir, "backend.crt"), filepath.Join(dir, "backend.key")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certPath, certPEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	roots = x509.NewCertPool()
	roots.AppendCertsFromPEM(certPEM)
	return certPath, keyPath, roots
}
