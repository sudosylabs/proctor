// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package tracing owns the node's opt-in OpenTelemetry tracer provider and
// OTLP/HTTP exporter. It never installs a process-global provider.
//
// Span names and attributes come only from closed sets (route templates, store
// operations, job types, outcomes) and server-generated request IDs.
// Credentials, user data, exam content, raw paths, SQL and error text never
// enter a span.
package tracing

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"strconv"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store/timerlayer"
)

const instrumentationName = "github.com/sudosylabs/proctor/server"

// Identity becomes the service resource attributes of every span.
type Identity struct {
	Version string
	NodeID  string
}

// Module owns the tracer provider. A disabled Module starts no exporter and
// hands out spans that record nothing.
type Module struct {
	mu        sync.Mutex
	current   *generation
	retired   map[*generation]struct{}
	identity  Identity
	errorLog  *log.Logger
	closed    bool
	closeOnce sync.Once
	closeErr  error
}

type generation struct {
	spans    sync.WaitGroup
	settings config.Tracing
	provider *sdktrace.TracerProvider
	tracer   trace.Tracer
	// propagator continues only W3C trace context; baggage is never accepted
	// because it can carry arbitrary caller-supplied content.
	propagator propagation.TraceContext

	closeOnce sync.Once
	closeErr  error
}

// New creates no exporter, goroutine or connection when tracing is disabled.
// errorLog receives exporter failures.
func New(settings config.Tracing, identity Identity, errorLog *log.Logger) (*Module, error) {
	m := &Module{identity: identity, errorLog: errorLog, retired: make(map[*generation]struct{})}
	g, err := newGeneration(settings, identity, errorLog)
	if err != nil {
		return nil, err
	}
	m.current = g
	return m, nil
}

func newGeneration(settings config.Tracing, identity Identity, errorLog *log.Logger) (*generation, error) {
	if !settings.Enabled {
		return &generation{settings: settings, tracer: noop.NewTracerProvider().Tracer(instrumentationName)}, nil
	}
	exporter, err := otlptracehttp.New(
		context.Background(),
		otlptracehttp.WithEndpointURL(settings.EndpointURL),
		// Always set, even when empty, so configuration is the only header
		// source: the SDK would otherwise read OTEL_EXPORTER_OTLP_HEADERS.
		// Header values are credentials and never enter a log or span.
		otlptracehttp.WithHeaders(maps.Clone(settings.Headers)),
		otlptracehttp.WithTimeout(settings.ExportTimeout.Duration),
	)
	if err != nil {
		return nil, fmt.Errorf("construct OTLP/HTTP trace exporter: %w", err)
	}
	if errorLog != nil {
		// The SDK reports export failures through the OpenTelemetry error
		// handler; route them to the operational log instead of stderr.
		otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {
			errorLog.Print("trace export failed")
		}))
	}
	return generationWithProcessor(settings, identity, sdktrace.NewBatchSpanProcessor(exporter)), nil
}

func newModule(settings config.Tracing, identity Identity, processor sdktrace.SpanProcessor) *Module {
	return &Module{current: generationWithProcessor(settings, identity, processor), identity: identity, retired: make(map[*generation]struct{})}
}

func generationWithProcessor(settings config.Tracing, identity Identity, processor sdktrace.SpanProcessor) *generation {
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithResource(resource.NewSchemaless(
			attribute.String("service.name", "proctor"),
			attribute.String("service.version", identity.Version),
			attribute.String("service.instance.id", identity.NodeID),
		)),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(settings.SampleRatio))),
		sdktrace.WithSpanProcessor(processor),
	)
	return &generation{settings: settings, provider: provider, tracer: provider.Tracer(instrumentationName)}
}

// Enabled reports whether spans are recorded and exported.
func (m *Module) Enabled() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.closed && m.current.provider != nil
}

// Apply publishes a new exporter. Existing spans retain their generation until End.
func (m *Module) Apply(settings config.Tracing) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return fmt.Errorf("tracing module is closed")
	}
	next, err := newGeneration(settings, m.identity, m.errorLog)
	if err != nil {
		return err
	}
	old := m.current
	m.current = next
	m.retired[old] = struct{}{}
	go func() {
		old.spans.Wait()
		if err := old.close(context.Background()); err != nil && m.errorLog != nil {
			m.errorLog.Print("retired trace exporter shutdown failed")
		}
		m.mu.Lock()
		delete(m.retired, old)
		m.mu.Unlock()
	}()
	return nil
}

func (m *Module) acquire() *generation {
	m.mu.Lock()
	defer m.mu.Unlock()
	g := m.current
	g.spans.Add(1)
	return g
}

// Close flushes buffered spans and stops the exporter. The flush ends when ctx,
// the caller's shutdown budget, ends or after the configured shutdown timeout,
// whichever comes first. It is idempotent and safe on a disabled module.
func (m *Module) Close(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.closeOnce.Do(func() {
		m.mu.Lock()
		m.closed = true
		gens := []*generation{m.current}
		for g := range m.retired {
			gens = append(gens, g)
		}
		m.mu.Unlock()
		for _, g := range gens {
			m.closeErr = errors.Join(m.closeErr, g.close(ctx))
		}
	})
	return m.closeErr
}

func (m *generation) close(ctx context.Context) error {
	if m.provider == nil {
		return nil
	}
	m.closeOnce.Do(func() {
		shutdownCtx, cancel := context.WithTimeout(ctx, m.settings.ShutdownTimeout.Duration)
		defer cancel()
		if err := m.provider.Shutdown(shutdownCtx); err != nil {
			m.closeErr = fmt.Errorf("shut down tracer provider: %w", err)
		}
	})
	return m.closeErr
}

// HTTPRequest is one inbound request's server span; End is safe to call twice.
type HTTPRequest struct {
	generation *generation
	span       trace.Span
	method     string
	once       sync.Once
}

// StartRequest continues the caller's W3C trace context only when
// ContinueParent is set, which the transport does only for a trusted proxy, so
// an untrusted client cannot choose the trace or force sampling. Method must
// already be bounded.
func (m *Module) StartRequest(ctx context.Context, request route.TracedRequest) (context.Context, route.RequestSpan) {
	g := m.acquire()
	method, requestID := request.Method, request.RequestID
	if request.ContinueParent && g.provider != nil {
		ctx = g.propagator.Extract(ctx, propagation.HeaderCarrier(request.Header))
	} else {
		// Discard any span the caller's context already carries so an
		// untrusted request always starts a new root trace.
		ctx = trace.ContextWithSpanContext(ctx, trace.SpanContext{})
	}
	attributes := []attribute.KeyValue{attribute.String("http.request.method", method)}
	if requestID != "" {
		attributes = append(attributes, attribute.String("proctor.request_id", requestID))
	}
	ctx, span := g.tracer.Start(ctx, method, trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(attributes...))
	return ctx, &HTTPRequest{generation: g, span: span, method: method}
}

// SetRoute names the span by its route template, never the raw path.
func (r *HTTPRequest) SetRoute(route string) {
	if r == nil || route == "" {
		return
	}
	r.span.SetName(r.method + " " + route)
	r.span.SetAttributes(attribute.String("http.route", route))
}

// End records the status and ends the span; later calls, such as after a
// protocol upgrade, are ignored.
func (r *HTTPRequest) End(status int) {
	if r == nil {
		return
	}
	r.once.Do(func() {
		r.span.SetAttributes(attribute.Int("http.response.status_code", status))
		if status >= http.StatusInternalServerError {
			r.span.SetStatus(codes.Error, strconv.Itoa(status))
		}
		r.span.End()
		r.generation.spans.Done()
	})
}

// StartOperation records only under an existing recording span, so background
// polling never creates root traces. The span carries the operation name only,
// never arguments, SQL or rows.
func (m *Module) StartOperation(ctx context.Context, operation timerlayer.Operation) (context.Context, func(timerlayer.Outcome)) {
	if !trace.SpanFromContext(ctx).IsRecording() {
		return ctx, func(timerlayer.Outcome) {}
	}
	name := operation.String()
	g := m.acquire()
	ctx, span := g.tracer.Start(ctx, "store "+name, trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(
		attribute.String("db.system.name", "postgresql"),
		attribute.String("db.operation.name", name),
	))
	var once sync.Once
	return ctx, func(outcome timerlayer.Outcome) {
		once.Do(func() {
			if outcome != timerlayer.OutcomeSuccess {
				span.SetStatus(codes.Error, "store operation failed")
			}
			span.End()
			g.spans.Done()
		})
	}
}

// StartExecution starts a new root span for a claimed job, recording only its
// type and outcome. A canceled, relinquished or shut-down execution is not an
// error: the job runs again elsewhere.
func (m *Module) StartExecution(ctx context.Context, jobType model.JobType) (context.Context, func(job.ExecutionOutcome)) {
	g := m.acquire()
	ctx, span := g.tracer.Start(
		trace.ContextWithSpanContext(ctx, trace.SpanContext{}),
		"job "+string(jobType),
		trace.WithNewRoot(),
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(attribute.String("proctor.job.type", string(jobType))),
	)
	var once sync.Once
	return ctx, func(outcome job.ExecutionOutcome) {
		once.Do(func() {
			span.SetAttributes(attribute.String("proctor.job.outcome", string(outcome)))
			switch outcome {
			case job.ExecutionSucceeded, job.ExecutionCanceled, job.ExecutionRelinquished, job.ExecutionShutdown:
			default:
				span.SetStatus(codes.Error, string(outcome))
			}
			span.End()
			g.spans.Done()
		})
	}
}

var (
	_ route.Tracing     = (*Module)(nil)
	_ timerlayer.Tracer = (*Module)(nil)
	_ job.Tracer        = (*Module)(nil)
)

// Correlation returns the trace and span IDs of the span ctx carries, for
// log correlation. ok is false when ctx carries no valid span.
func Correlation(ctx context.Context) (traceID, spanID string, ok bool) {
	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		return "", "", false
	}
	return spanContext.TraceID().String(), spanContext.SpanID().String(), true
}
