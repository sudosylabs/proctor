// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package metrics

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"strings"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/internal/tlscert"
)

// profilingPrefix is the path under which the opt-in Go profiling handlers
// are served. They exist only on this authenticated, node-local listener.
const profilingPrefix = "/debug/pprof/"

// routes maps the listener's closed path set. The scrape endpoint is always
// present; the Go runtime profiles are added only when profiling is enabled.
// The command-line handler is never registered because process arguments can
// carry operator secrets.
func routes(profiling bool, scrape http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/metrics" && request.Method == http.MethodGet {
			scrape.ServeHTTP(writer, request)
			return
		}

		if !profiling || !strings.HasPrefix(request.URL.Path, profilingPrefix) {
			http.NotFound(writer, request)
			return
		}

		name := strings.TrimPrefix(request.URL.Path, profilingPrefix)
		if request.Method != http.MethodGet && (name != "symbol" || request.Method != http.MethodPost) {
			http.NotFound(writer, request)
			return
		}

		switch name {
		case "cmdline":
			http.NotFound(writer, request)
		case "profile":
			pprof.Profile(writer, request)
		case "symbol":
			pprof.Symbol(writer, request)
		case "trace":
			pprof.Trace(writer, request)
		default:
			// Index serves the listing for the bare prefix and every named
			// runtime profile (heap, goroutine, allocs, block, mutex,
			// threadcreate) beneath it.
			pprof.Index(writer, request)
		}
	})
}

// authorize applies the listener-wide response headers and bearer
// authentication before any route, so profiling shares the scrape credential.
func authorize(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		if token != "" {
			got := request.Header.Get("Authorization")
			want := "Bearer " + token
			gotDigest := sha256.Sum256([]byte(got))
			wantDigest := sha256.Sum256([]byte(want))
			if subtle.ConstantTimeCompare(gotDigest[:], wantDigest[:]) != 1 {
				writer.Header().Set("WWW-Authenticate", "Bearer")
				http.Error(writer, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(writer, request)
	})
}

func (m *Module) Start(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("metrics module is closed")
	}
	if m.started {
		return errors.New("metrics module is already started")
	}

	if !m.settings.Enabled {
		m.started = true
		return nil
	}
	if err := m.replaceListener(ctx, m.settings, m.handler); err != nil {
		return err
	}
	m.started = true
	return nil
}

// Apply replaces the scrape listener after preparing its certificate, socket and handlers.
func (m *Module) Apply(ctx context.Context, settings config.Metrics) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("metrics module is closed")
	}
	handler := m.scrapeHandler(settings)
	if m.started {
		if err := m.replaceListener(ctx, settings, handler); err != nil {
			return err
		}
	}
	m.settings, m.handler = settings, handler
	return nil
}

// socketFor duplicates our listening socket when a change retains its address.
// The old server continues accepting until the replacement is ready.
func (m *Module) socketFor(ctx context.Context, address string) (net.Listener, error) {
	if m.socket != nil && m.settings.ListenAddress == address {
		file, err := m.socket.File()
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return net.FileListener(file)
	}
	return (&net.ListenConfig{}).Listen(ctx, "tcp", address)
}

func (m *Module) replaceListener(ctx context.Context, settings config.Metrics, handler http.Handler) error {
	old := m.server
	if !settings.Enabled {
		if old != nil {
			_ = old.Close()
			<-m.done
		}
		m.listener, m.socket, m.server, m.done, m.certificate = nil, nil, nil, nil, nil
		return nil
	}
	var certificate *tlscert.Static
	if settings.TLS.CertificateFile != "" {
		certificate = tlscert.New(settings.TLS.CertificateFile, settings.TLS.PrivateKeyFile, func(err error) {
			if m.errorLog != nil {
				m.errorLog.Printf("metrics TLS certificate reload failed: %v", err)
			}
		})
		if err := certificate.Reload(); err != nil {
			return fmt.Errorf("load metrics TLS identity: %w", err)
		}
	}
	listener, err := m.socketFor(ctx, settings.ListenAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", settings.ListenAddress, err)
	}
	if err = ctx.Err(); err != nil {
		_ = listener.Close()
		return err
	}
	socket, ok := listener.(*net.TCPListener)
	if !ok {
		_ = listener.Close()
		return errors.New("metrics requires a TCP listener")
	}
	if certificate != nil {
		listener = tls.NewListener(socket, &tls.Config{GetCertificate: certificate.GetCertificate, MinVersion: tls.VersionTLS12})
	}
	server := &http.Server{
		Handler: handler, ErrorLog: m.errorLog,
		ReadHeaderTimeout: settings.ReadHeaderTimeout.Duration,
		ReadTimeout:       settings.ReadTimeout.Duration, WriteTimeout: settings.WriteTimeout.Duration,
		IdleTimeout: settings.IdleTimeout.Duration, MaxHeaderBytes: 16 << 10,
	}
	done := make(chan struct{})
	if old != nil {
		_ = old.Close()
		<-m.done
	}
	m.listener, m.socket, m.server, m.done, m.certificate = listener, socket, server, done, certificate
	go func() {
		defer close(done)
		serveErr := server.Serve(listener)
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) && !errors.Is(serveErr, net.ErrClosed) {
			select {
			case m.failures <- serveErr:
			default:
			}
		}
	}()
	return nil
}

// ServingAddress reports whether this node already owns the proposed metrics socket.
func (m *Module) ServingAddress(address string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.closed && m.socket != nil && m.settings.ListenAddress == address
}

// ReloadCertificates reloads the metrics listener's operator-managed TLS key
// pair, as the main listener's does on SIGHUP. On failure the previous pair
// stays in service. It is a no-op before Start and without TLS.
func (m *Module) ReloadCertificates() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	certificate := m.certificate
	m.mu.Unlock()
	if certificate == nil {
		return nil
	}
	return certificate.Reload()
}

func (m *Module) Failures() <-chan error {
	if m == nil {
		return nil
	}
	return m.failures
}

func (m *Module) SetReady(ready bool) {
	if m != nil {
		m.ready.Store(ready)
	}
}

// Close stops the metrics listener. The graceful drain ends when ctx, the
// caller's shutdown budget, ends or after the configured shutdown timeout,
// whichever comes first; connections that remain are then closed. Close is
// idempotent, and every caller shares the first result.
func (m *Module) Close(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.closeOnce.Do(func() {
		m.closeErr = m.close(ctx)
		close(m.closeDone)
	})
	<-m.closeDone
	return m.closeErr
}

func (m *Module) close(budget context.Context) error {
	m.mu.Lock()
	m.closed = true
	server, listener, done := m.server, m.listener, m.done
	timeout := m.settings.ShutdownTimeout.Duration
	m.mu.Unlock()
	m.ready.Store(false)
	if server == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(budget, timeout)
	defer cancel()
	shutdownErr := server.Shutdown(ctx)
	var forceErr error
	if shutdownErr != nil {
		forceErr = server.Close()
	}
	var closeErr error
	if listener != nil {
		closeErr = listener.Close()
	}
	if errors.Is(closeErr, net.ErrClosed) {
		closeErr = nil
	}
	if done != nil {
		<-done
	}
	return errors.Join(shutdownErr, forceErr, closeErr)
}
