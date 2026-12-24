// Command iosserver runs a disposable, loopback-only pair of TLS front ends
// over the production Jigsmith binary. It never inherits deployment settings.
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
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/momja/Jigsmith/internal/mockllm"
)

type features struct {
	mockModel     bool
	schedule      bool
	legacyPairing bool
}

func main() {
	var use features
	port := flag.Int("port", 19443, "app HTTPS port (the render host uses the next port)")
	udid := flag.String("udid", "", "trust this run's ephemeral CA on this dedicated Simulator")
	flag.BoolVar(&use.mockModel, "mock-model", true, "configure the local model stub and a disposable platform key")
	flag.BoolVar(&use.schedule, "scheduled-sample", false, "allow the optional scheduled reading sample from raw.githubusercontent.com")
	flag.BoolVar(&use.legacyPairing, "legacy-pairing", false, "test operator codes without login, model or connections on loopback")
	flag.Parse()
	if err := run(*port, *udid, use); err != nil {
		log.Fatal(err)
	}
}

func run(port int, udid string, use features) (err error) {
	if use.legacyPairing && use.schedule {
		return errors.New("the scheduled sample requires test accounts")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	dir, err := os.MkdirTemp("", "jigsmith-ios-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	root := filepath.Join(dir, "test-root.pem")
	cert, err := certificate(root)
	if err != nil {
		return err
	}
	if udid != "" {
		if udid == "booted" || len(udid) != 36 {
			return errors.New("pass the dedicated Simulator UDID")
		}
		cmd := exec.CommandContext(ctx, "xcrun", "simctl", "keychain", udid, "add-root-cert", root)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}
	}
	app := fmt.Sprintf("https://localhost:%d", port)
	render := fmt.Sprintf("https://127.0.0.1:%d", port+1)
	settings := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "DATA_DIR=" + dir, "AUTH_TOKEN=" + rand.Text(),
		"APP_ORIGIN=" + app, "RENDER_ORIGIN=" + render, "NODE_EXTRA_CA_CERTS=" + root, "SSL_CERT_FILE=" + root}
	// The real manager isolates Pi's environment from the server. Supply
	// only the ephemeral public CA in the disposable executable directory.
	if _, err := exec.LookPath("pi"); err == nil {
		wrapper := filepath.Join(dir, "pi-with-test-root")
		const script = `#!/bin/sh
set -eu
export NODE_EXTRA_CA_CERTS="$(dirname "$0")/test-root.pem"
export SSL_CERT_FILE="$NODE_EXTRA_CA_CERTS"
exec pi "$@"
`
		if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
			return err
		}
		settings = append(settings, "PI_BIN="+wrapper)
	}
	// This only enables the operator side. The test account still has
	// to approve the origin, grant relay access and create a schedule.
	if use.schedule {
		settings = append(settings, "RELAY_ENABLED=true", "RELAY_SCHEDULES_ENABLED=true",
			"RELAY_ALLOW_ORIGINS=https://raw.githubusercontent.com")
	}
	users := []string{"iris", "sam", "lee"}
	if use.legacyPairing {
		// The real operator must still issue a code. Never include one in logs.
		users = nil
		settings = append(settings, "JIGSMITH_LEGACY_NO_LOGIN=1", "MOBILE_LEGACY_PAIRING=1")
	} else if use.mockModel {
		mock, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		defer func() { _ = mock.Close() }()
		go serve(mock, mockllm.Handler(), cancel)
		settings = append(settings, "MOCK_LLM_URL=http://"+mock.Addr().String(),
			"AGENT_PROVIDER=jigsmith-mock", "AGENT_MODEL=jigsmith-mock-1", "AGENT_API_KEY="+rand.Text(),
			"AGENT_SPEND_CAP_OWNER_CENTS=500")
	}
	backend, err := proxy(port, cert, dir, cancel)
	if err != nil {
		return err
	}
	renderBackend, err := proxy(port+1, cert, dir, cancel)
	if err != nil {
		return err
	}
	settings = append(settings, "ADDR="+backend, "RENDER_ADDR="+renderBackend)
	command := func(name string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, name, args...)
		// Let the launcher handle Ctrl-C once. Otherwise the foreground
		// server can exit first and look like a crash during clean shutdown.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Env = settings
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd
	}
	// These synthetic credentials exist only in this run's temporary database.
	for _, name := range users {
		user := command("bin/server", "user", "add", name)
		user.Stdin = strings.NewReader("sample-" + name + "-only\n")
		if err := user.Run(); err != nil {
			return err
		}
	}
	restart := make(chan os.Signal, 1)
	signal.Notify(restart, syscall.SIGUSR1)
	defer signal.Stop(restart)
	server := command("bin/server")
	if err := server.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	watch := func(cmd *exec.Cmd) { go func() { done <- cmd.Wait() }() }
	watch(server)
	defer func() {
		cancel()
		if server != nil {
			<-done
		}
	}()
	client := &http.Client{Timeout: time.Second}
	for attempt := 0; ; attempt++ {
		response, err := client.Get("http://" + backend + "/api/mobile/v1/capabilities")
		if err == nil {
			response.Body.Close()
			if response.StatusCode != 200 {
				return fmt.Errorf("capabilities: %s", response.Status)
			}
			break
		}
		if attempt > 100 || ctx.Err() != nil {
			return fmt.Errorf("server startup: %w", err)
		}
		select {
		case err := <-done:
			server = nil
			return fmt.Errorf("server exited during startup: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := command("python3", "scripts/seed-samples.py", "--api", "http://"+backend).Run(); err != nil {
		return err
	}
	fmt.Printf("Ready %s (render %s)\nRun directory %s\n", app, render, dir)
	fmt.Printf("Test launcher PID %d (USR1 restarts bin/server)\n", os.Getpid())
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-done:
			server = nil
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("server exited: %v", err)
		case <-restart:
			if err := server.Process.Signal(syscall.SIGTERM); err != nil {
				return err
			}
			<-done
			server = command("bin/server")
			if err := server.Start(); err != nil {
				server = nil
				return err
			}
			watch(server)
		}
	}
}

func serve(listener net.Listener, handler http.Handler, cancel context.CancelFunc) {
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	if err := server.Serve(listener); err != nil && !errors.Is(err, net.ErrClosed) {
		log.Print(err)
		cancel()
	}
}

func proxy(port int, cert tls.Certificate, dir string, cancel context.CancelFunc) (string, error) {
	listener, err := tls.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port), &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		return "", err
	}
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", errors.Join(err, listener.Close())
	}
	target := &url.URL{Scheme: "http", Host: socket.Addr().String()}
	if err := socket.Close(); err != nil {
		return "", errors.Join(err, listener.Close())
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	// Test transport faults affect only a matching, already-completed request.
	// Removing the marker first ensures the next reconciliation can get through.
	proxy.ModifyResponse = func(r *http.Response) error {
		path := r.Request.URL.Path
		if strings.HasSuffix(path, "/actions") && r.StatusCode == 200 && os.Remove(filepath.Join(dir, "drop-action")) == nil {
			return errors.New("test response loss after commit")
		}
		if strings.HasSuffix(path, "/projection") && os.Remove(filepath.Join(dir, "delay-projection")) == nil {
			time.Sleep(6 * time.Second)
		}
		return nil
	}
	go serve(listener, proxy, cancel)
	return target.Host, nil
}

// The root key exists only in memory. The leaf and CA expire within a day.
func certificate(path string) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Jigsmith disposable Simulator CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	if err = os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		return tls.Certificate{}, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore: root.NotBefore, NotAfter: root.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	encoded, err := x509.CreateCertificate(rand.Reader, leaf, root, &leafKey.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{encoded, der}, PrivateKey: leafKey}, nil
}
