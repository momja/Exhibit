// jigsmith-run serves an exported browser app with a local, credential-aware
// relay. It executes no artifact code and needs no JavaScript runtime.
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/momja/Jigsmith/internal/bundle"
	"github.com/momja/Jigsmith/internal/exhibitcompat"
	"github.com/momja/Jigsmith/internal/messages"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8787", messages.Text(messages.EnglishUS, "cmd.jigsmithRun.addrFlag"))
	publicHost := flag.String("public-host", "", messages.Text(messages.EnglishUS, "cmd.jigsmithRun.publicHostFlag"))
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, messages.Text(messages.EnglishUS, "cmd.jigsmithRun.usage"))
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	filename := flag.Arg(0)
	app, err := bundle.Read(filename)
	if err != nil {
		log.Fatal(err)
	}
	statePath := filepath.Join(filename, "state.json")
	if info, err := os.Stat(filename); err == nil && !info.IsDir() {
		statePath = strings.TrimSuffix(filename, filepath.Ext(filename)) + ".state.json"
	}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()
	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		log.Fatal(err)
	}
	hosts := []string{net.JoinHostPort(host, port)}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		for _, alias := range []string{"localhost", "127.0.0.1", "::1"} {
			hosts = append(hosts, net.JoinHostPort(alias, port))
		}
	}
	if *publicHost != "" {
		hosts = append(hosts, *publicHost)
	}
	handler, err := bundle.NewServer(app, bundle.ServerOptions{AllowedHosts: hosts, StatePath: statePath, ConnectionsJSON: exhibitcompat.Getenv("JIGSMITH_CONNECTIONS")})
	if err != nil {
		log.Fatal(err)
	}
	defer handler.Close()
	display := listener.Addr().String()
	if *publicHost != "" {
		display = *publicHost
	}
	log.Print(runningLine(app.Manifest.Title, display))
	log.Print(messages.Text(messages.EnglishUS, "cmd.jigsmithRun.credentialsHint", "path", statePath))
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 25 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 64 << 10}
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

// runningLine is the startup log line. The title comes from the bundle, so it
// is quoted: a newline or quotation mark in it cannot forge another line.
func runningLine(title, address string) string {
	return messages.Text(messages.EnglishUS, "cmd.jigsmithRun.running", "title", strconv.Quote(title), "address", address)
}
