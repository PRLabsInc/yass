package kvm_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/PRLabsInc/yass/internal/runtime/kvm"
)

func TestAllocateUniqueCIDAndIPAndRelease(t *testing.T) {
	dir := t.TempDir()
	b, err := kvm.NewUnchecked(kvm.Config{DataDir: dir, ZFSPool: "testpool"})
	if err != nil {
		t.Fatalf("NewUnchecked: %v", err)
	}

	s1, err := b.AllocateState("yx_1", "allow")
	if err != nil {
		t.Fatalf("alloc 1: %v", err)
	}
	s2, err := b.AllocateState("yx_2", "deny")
	if err != nil {
		t.Fatalf("alloc 2: %v", err)
	}
	s3, err := b.AllocateState("yx_3", "allow")
	if err != nil {
		t.Fatalf("alloc 3: %v", err)
	}

	if s1.CID == s2.CID || s2.CID == s3.CID || s1.CID < 3 {
		t.Fatalf("expected unique CIDs >= 3, got %d, %d, %d", s1.CID, s2.CID, s3.CID)
	}
	if s1.IP == s2.IP || s2.IP == s3.IP {
		t.Fatalf("expected unique IPs, got %s, %s, %s", s1.IP, s2.IP, s3.IP)
	}
	if !strings.HasPrefix(s1.IP, "10.99.") || !strings.HasPrefix(s3.IP, "10.99.") {
		t.Fatalf("expected allow VMs on 10.99.x.y, got %s and %s", s1.IP, s3.IP)
	}
	if !strings.HasPrefix(s2.IP, "10.97.") {
		t.Fatalf("expected deny VM on 10.97.x.y, got %s", s2.IP)
	}
	if s1.TAP == s2.TAP {
		t.Fatalf("expected unique TAPs, got %s, %s", s1.TAP, s2.TAP)
	}

	ip2, err := b.IP(context.Background(), "yx_2")
	if err != nil || ip2 != s2.IP {
		t.Fatalf("IP(yx_2) = %q, %v; want %q", ip2, err, s2.IP)
	}
}

func TestDialHybridVsockHandshake(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "test.vsock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		if strings.TrimSpace(line) == fmt.Sprintf("CONNECT %d", kvm.GuestVsockPort) {
			_, _ = conn.Write([]byte("OK 1073741824\nhello"))
		} else {
			_, _ = conn.Write([]byte("ERR bad port\n"))
		}
	}()

	conn, err := kvm.DialHybridVsock(context.Background(), sock, kvm.GuestVsockPort)
	if err != nil {
		t.Fatalf("DialHybridVsock: %v", err)
	}
	defer conn.Close()

	buf := make([]byte, 5)
	if _, err := conn.Read(buf); err != nil {
		t.Fatalf("read payload after handshake: %v", err)
	}
	if string(buf) != "hello" {
		t.Fatalf("got %q, want %q", string(buf), "hello")
	}
}

func TestHostNetworkIPTablesRules(t *testing.T) {
	rules := kvm.HostNetworkIPTablesRules("yassbr0", "yassbr-deny", "eth0", true)
	var hasNAT, hasFwdOut, hasFwdReturn, hasDenyFwd, hasProxyIn, hasDropIn bool
	for _, r := range rules {
		joined := strings.Join(r.Spec, " ")
		if r.Table == "nat" && r.Chain == "POSTROUTING" && strings.Contains(joined, "10.99.0.0/16") && strings.Contains(joined, "MASQUERADE") {
			hasNAT = true
		}
		if r.Chain == "DOCKER-USER" && r.Front && joined == "-i yassbr0 -o eth0 -j ACCEPT" {
			hasFwdOut = true
		}
		if r.Chain == "DOCKER-USER" && r.Front && strings.Contains(joined, "-i eth0 -o yassbr0") && strings.Contains(joined, "ESTABLISHED,RELATED") {
			hasFwdReturn = true
		}
		if r.Chain == "DOCKER-USER" && r.Front && joined == "-i yassbr-deny -j DROP" {
			hasDenyFwd = true
		}
		if r.Chain == "INPUT" && joined == "-i yassbr-deny -p tcp --dport 7743 -j ACCEPT" {
			hasProxyIn = true
		}
		if r.Chain == "INPUT" && joined == "-i yassbr-deny -j DROP" {
			hasDropIn = true
		}
	}
	if !hasNAT || !hasFwdOut || !hasFwdReturn || !hasDenyFwd || !hasProxyIn || !hasDropIn {
		t.Fatalf("missing expected rules: nat=%v fwdOut=%v fwdReturn=%v denyFwd=%v proxyIn=%v dropIn=%v",
			hasNAT, hasFwdOut, hasFwdReturn, hasDenyFwd, hasProxyIn, hasDropIn)
	}

	noDocker := kvm.HostNetworkIPTablesRules("yassbr0", "yassbr-deny", "eth0", false)
	for _, r := range noDocker {
		if r.Chain == "DOCKER-USER" {
			t.Fatalf("unexpected DOCKER-USER chain when hasDockerUser=false")
		}
	}
}

func TestHibernateAndRestoreAPISequence(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ykvm-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	b, err := kvm.NewUnchecked(kvm.Config{DataDir: dir, ZFSPool: "testpool"})
	if err != nil {
		t.Fatalf("NewUnchecked: %v", err)
	}

	sock := filepath.Join(dir, "ch.api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	var mu sync.Mutex
	var calls []string
	var snapURL, restoreURL string

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/api/v1/vm.snapshot" {
			var p map[string]string
			_ = json.NewDecoder(r.Body).Decode(&p)
			snapURL = p["destination_url"]
		}
		if r.URL.Path == "/api/v1/vm.restore" {
			var p map[string]string
			_ = json.NewDecoder(r.Body).Decode(&p)
			restoreURL = p["source_url"]
		}
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	hibDir := filepath.Join(dir, "yx_1.hibernate")
	if err := b.HibernateToDir(context.Background(), sock, hibDir); err != nil {
		t.Fatalf("HibernateToDir: %v", err)
	}
	if err := b.RestoreFromDir(context.Background(), sock, hibDir); err != nil {
		t.Fatalf("RestoreFromDir: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"PUT /api/v1/vm.pause",
		"PUT /api/v1/vm.snapshot",
		"PUT /api/v1/vm.shutdown",
		"PUT /api/v1/vm.restore",
		"PUT /api/v1/vm.resume",
	}
	if strings.Join(calls, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	if snapURL != "file://"+hibDir || restoreURL != "file://"+hibDir {
		t.Fatalf("unexpected urls: snap=%q restore=%q", snapURL, restoreURL)
	}
}
