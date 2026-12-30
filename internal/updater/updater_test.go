package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestZip(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildTestTarGz(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	if err := tw.WriteHeader(&tar.Header{
		Name: name,
		Mode: 0o755,
		Size: int64(len(content)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRunUpdatesBinaryWithAuthAndChecksum(t *testing.T) {
	newBin := []byte("#!/bin/sh\necho yah v0.2.0\n")
	archiveName := ArchiveName("v0.2.0", "darwin", "arm64")
	archiveBytes := buildTestTarGz(t, "yah", newBin)
	checksums := fmt.Sprintf("%s  %s\n", sha256Hex(archiveBytes), archiveName)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/repos/avganka/yet-another-harness/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v0.2.0",
				Assets: []githubAsset{
					{Name: archiveName, URL: srv.URL + "/assets/1"},
					{Name: "checksums.txt", URL: srv.URL + "/assets/2"},
				},
			})
		case "/assets/1":
			if r.Header.Get("Accept") != "application/octet-stream" {
				http.Error(w, "missing octet-stream", http.StatusBadRequest)
				return
			}
			_, _ = w.Write(archiveBytes)
		case "/assets/2":
			_, _ = w.Write([]byte(checksums))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	execPath := filepath.Join(dir, "yah")
	if err := os.WriteFile(execPath, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		CurrentVersion: "v0.1.0",
		Token:          "secret-token",
		GOOS:           "darwin",
		GOARCH:         "arm64",
		ExecutablePath: execPath,
		APIBaseURL:     srv.URL,
		Stdout:         &out,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !res.Updated || res.LatestVersion != "v0.2.0" {
		t.Fatalf("unexpected result: %+v", res)
	}
	got, err := os.ReadFile(execPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, newBin) {
		t.Fatalf("binary not replaced: got %q, want %q", got, newBin)
	}
	if !strings.Contains(out.String(), "yah sync") {
		t.Fatalf("expected hint for yah sync in output, got: %s", out.String())
	}
}

func TestRunSkipsWhenUpToDate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(githubRelease{TagName: "v0.1.0"})
	}))
	defer srv.Close()

	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		CurrentVersion: "0.1.0",
		Token:          "tok",
		APIBaseURL:     srv.URL,
		Stdout:         &out,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !res.UpToDate || res.Updated {
		t.Fatalf("expected UpToDate=true, Updated=false, got %+v", res)
	}
}

func TestRunCheckOnlyDoesNotModifyBinary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(githubRelease{TagName: "v0.2.0"})
	}))
	defer srv.Close()

	dir := t.TempDir()
	execPath := filepath.Join(dir, "yah")
	if err := os.WriteFile(execPath, []byte("original"), 0o755); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		CurrentVersion: "v0.1.0",
		Token:          "tok",
		CheckOnly:      true,
		ExecutablePath: execPath,
		APIBaseURL:     srv.URL,
		Stdout:         &out,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Updated || res.UpToDate {
		t.Fatalf("unexpected result: %+v", res)
	}
	got, _ := os.ReadFile(execPath)
	if string(got) != "original" {
		t.Fatalf("binary was modified during --check")
	}
}

func TestRunRejectsBadChecksum(t *testing.T) {
	archiveName := ArchiveName("v0.2.0", "linux", "amd64")
	archiveBytes := buildTestTarGz(t, "yah", []byte("bin"))

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/avganka/yet-another-harness/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v0.2.0",
				Assets: []githubAsset{
					{Name: archiveName, URL: srv.URL + "/assets/1"},
					{Name: "checksums.txt", URL: srv.URL + "/assets/2"},
				},
			})
		case "/assets/1":
			_, _ = w.Write(archiveBytes)
		case "/assets/2":
			_, _ = w.Write([]byte("0000000000000000000000000000000000000000000000000000000000000000  " + archiveName + "\n"))
		}
	}))
	defer srv.Close()

	_, err := Run(context.Background(), Options{
		CurrentVersion: "v0.1.0",
		Token:          "tok",
		GOOS:           "linux",
		GOARCH:         "amd64",
		ExecutablePath: filepath.Join(t.TempDir(), "yah"),
		APIBaseURL:     srv.URL,
	})
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected SHA-256 mismatch error, got: %v", err)
	}
}

func TestRunPrivateRepoHintWhenNoToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("YAH_GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("PATH", t.TempDir()) // ensure `gh` is not found

	_, err := Run(context.Background(), Options{
		CurrentVersion: "v0.1.0",
		APIBaseURL:     srv.URL,
	})
	if err == nil || !strings.Contains(err.Error(), "gh auth login") {
		t.Fatalf("expected private repo auth hint, got: %v", err)
	}
}

func TestRunUpdatesWindowsZipBinary(t *testing.T) {
	newBin := []byte("MZ-fake-windows-exe-v0.2.0")
	archiveName := ArchiveName("v0.2.0", "windows", "amd64")
	if !strings.HasSuffix(archiveName, ".zip") {
		t.Fatalf("expected .zip archive for windows, got %s", archiveName)
	}
	archiveBytes := buildTestZip(t, "yah.exe", newBin)
	checksums := fmt.Sprintf("%s  %s\n", sha256Hex(archiveBytes), archiveName)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/avganka/yet-another-harness/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v0.2.0",
				Assets: []githubAsset{
					{Name: archiveName, URL: srv.URL + "/assets/1"},
					{Name: "checksums.txt", URL: srv.URL + "/assets/2"},
				},
			})
		case "/assets/1":
			_, _ = w.Write(archiveBytes)
		case "/assets/2":
			_, _ = w.Write([]byte(checksums))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	execPath := filepath.Join(dir, "yah.exe")
	if err := os.WriteFile(execPath, []byte("old-exe"), 0o755); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		CurrentVersion: "v0.1.0",
		Token:          "tok",
		GOOS:           "windows",
		GOARCH:         "amd64",
		ExecutablePath: execPath,
		APIBaseURL:     srv.URL,
		Stdout:         &out,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !res.Updated {
		t.Fatalf("expected Updated=true, got %+v", res)
	}
	got, err := os.ReadFile(execPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, newBin) {
		t.Fatalf("windows binary not replaced: got %q, want %q", got, newBin)
	}
}

func TestLocalVersionCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(githubRelease{TagName: "v0.2.0"})
	}))
	defer srv.Close()
	for _, version := range []string{"v0.3.0-dirty", "v0.3.0-rc.2+gabc", "v0.2.0+dev.3.g123", "v0.2.0-3-gabcdef-dirty"} {
		var out bytes.Buffer
		_, err := Run(t.Context(), Options{CurrentVersion: version, CheckOnly: true, Token: "tok", APIBaseURL: srv.URL, Stdout: &out})
		if err != nil || !strings.Contains(out.String(), "--force") || !strings.Contains(out.String(), "v0.2.0") || strings.Contains(out.String(), "Доступно обновление") {
			t.Fatal(err, out.String())
		}
	}
}
