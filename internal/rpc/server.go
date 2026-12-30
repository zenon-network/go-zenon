package rpc

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// httpGracefulShutdownTimeout bounds the graceful HTTP shutdown window before
// forcefully closing stalled connections (e.g. half-sent POST bodies) so
// Stop() unblocks io.ReadAll(r.Body), drains rpcLifecycle.wg, and exits cleanly (P7-37).
const httpGracefulShutdownTimeout = 1 * time.Second

// limitListener wraps a net.Listener with a strict concurrent TCP connection
// semaphore (e.g. 1,024 TCP conns for HTTP and WS, spec/08 §3.1).
type limitListener struct {
	net.Listener
	sem       chan struct{}
	closeOnce sync.Once
	done      chan struct{}
}

func newLimitListener(l net.Listener, maxConns int) *limitListener {
	if maxConns <= 0 {
		maxConns = DefaultMaxHTTPConnections
	}
	return &limitListener{
		Listener: l,
		sem:      make(chan struct{}, maxConns),
		done:     make(chan struct{}),
	}
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case l.sem <- struct{}{}:
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitConn{Conn: c, release: func() { <-l.sem }}, nil
}

func (l *limitListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

// rpcLifecycle coordinates graceful RPC shutdown across HTTPServer and WSServer:
// cancelling ctx aborts in-flight RPC loops promptly, stopMu+stopping prevents
// new handlers from entering wg after shutdown starts, and wait() guarantees
// every active HTTP/WS handler has released its MomentumStore / FrontierView /
// Pebble snapshot before Server.Stop() returns (P7-24).
type rpcLifecycle struct {
	ctx      context.Context
	cancel   context.CancelFunc
	stopMu   sync.RWMutex
	stopping bool
	wg       sync.WaitGroup
}

func newRPCLifecycle() *rpcLifecycle {
	ctx, cancel := context.WithCancel(context.Background())
	return &rpcLifecycle{
		ctx:    ctx,
		cancel: cancel,
	}
}

func (l *rpcLifecycle) tryEnter() bool {
	l.stopMu.RLock()
	if l.stopping {
		l.stopMu.RUnlock()
		return false
	}
	l.wg.Add(1)
	l.stopMu.RUnlock()
	return true
}

func (l *rpcLifecycle) leave() {
	l.wg.Done()
}

func (l *rpcLifecycle) beginStop() {
	l.cancel()
	l.stopMu.Lock()
	l.stopping = true
	l.stopMu.Unlock()
}

func (l *rpcLifecycle) wait() {
	l.wg.Wait()
}

// deriveContext derives a handler context canceled when EITHER reqCtx OR the
// server's shutdown context is canceled, with zero goroutine overhead on the
// happy path.
func (l *rpcLifecycle) deriveContext(reqCtx context.Context) (context.Context, func()) {
	return l.deriveContextWithDeadline(reqCtx, time.Time{})
}

// deriveContextWithDeadline derives a handler context canceled when reqCtx is
// canceled, the server shuts down, or deadline elapses (when !deadline.IsZero()).
func (l *rpcLifecycle) deriveContextWithDeadline(reqCtx context.Context, deadline time.Time) (context.Context, func()) {
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	if !deadline.IsZero() {
		ctx, cancel = context.WithDeadline(reqCtx, deadline)
	} else {
		ctx, cancel = context.WithCancel(reqCtx)
	}
	stopAfter := context.AfterFunc(l.ctx, cancel)
	return ctx, func() {
		stopAfter()
		cancel()
	}
}

// HTTPServer serves Zenon JSON-RPC 2.0 over HTTP with spec/08 §3.1 hardening:
//   - ReadTimeout 30s, WriteTimeout 30s, IdleTimeout 120s
//   - Atomic ConcurrencyGate (256 max concurrent requests) checked BEFORE body
//     read -> HTTP 503 + JSON-RPC -32005 when saturated
//   - Max body 5 MiB -> HTTP 413
//   - Max 1,024 TCP connections via limitListener
//   - Vhosts (default ["localhost"]; literal IPs & empty Host always pass)
//   - CORS headers + OPTIONS preflight
//   - gzip response compression when Accept-Encoding includes gzip
//   - Empty GET / -> 200 OK
//   - Graceful shutdown drain via rpcLifecycle + common.TaskGroup (P7-24)
type HTTPServer struct {
	cfg        Config
	dispatcher *Dispatcher
	gate       *ConcurrencyGate
	lc         *rpcLifecycle

	mu       sync.Mutex
	listener net.Listener
	srv      *http.Server
	tg       *common.TaskGroup
	addr     string
}

// NewHTTPServer constructs an HTTPServer bound to dispatcher and cfg.
func NewHTTPServer(cfg Config, dispatcher *Dispatcher) *HTTPServer {
	cfg = cfg.withDefaults()
	return &HTTPServer{
		cfg:        cfg,
		dispatcher: dispatcher,
		gate:       NewConcurrencyGate(cfg.MaxConcurrentHTTPRequest),
		lc:         newRPCLifecycle(),
	}
}

func (s *HTTPServer) attachLifecycle(lc *rpcLifecycle) {
	if lc == nil {
		return
	}
	if s.lc != nil && s.lc != lc {
		s.lc.cancel()
	}
	s.lc = lc
}

// Gate returns the HTTPServer's atomic ConcurrencyGate.
func (s *HTTPServer) Gate() *ConcurrencyGate { return s.gate }

// Handler returns the http.Handler for direct testing or embedding.
func (s *HTTPServer) Handler() http.Handler { return http.HandlerFunc(s.serveHTTP) }

// Addr returns the bound TCP address (host:port) after Start().
func (s *HTTPServer) Addr() string {
	s.mu.Lock()
	a := s.addr
	s.mu.Unlock()
	return a
}

// Start binds TCP on HTTPHost:HTTPPort (port 0 picks an ephemeral port) and
// begins serving under common.TaskGroup.
func (s *HTTPServer) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv != nil {
		return nil
	}
	listenAddr := net.JoinHostPort(s.cfg.HTTPHost, fmt.Sprintf("%d", s.cfg.HTTPPort))
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	limited := newLimitListener(ln, s.cfg.MaxHTTPConnections)
	srv := &http.Server{
		Handler:        http.HandlerFunc(s.serveHTTP),
		BaseContext:    func(net.Listener) context.Context { return s.lc.ctx },
		ReadTimeout:    HTTPReadTimeout,
		WriteTimeout:   HTTPWriteTimeout,
		IdleTimeout:    HTTPIdleTimeout,
		MaxHeaderBytes: 1 << 20,
	}

	tg := common.NewTaskGroup(ctx)
	tg.Go(func(_ context.Context) {
		_ = srv.Serve(limited)
	})

	s.listener = limited
	s.srv = srv
	s.tg = tg
	s.addr = ln.Addr().String()
	return nil
}

// Stop gracefully drains in-flight HTTP requests (canceling handler contexts
// immediately and waiting until every active handler releases its store views)
// and joins the server goroutine cleanly. Idempotent (P7-24).
func (s *HTTPServer) Stop() error {
	s.lc.beginStop()
	err := s.stopNoWait()
	s.lc.wait()
	return err
}

func (s *HTTPServer) stopNoWait() error {
	s.mu.Lock()
	srv := s.srv
	tg := s.tg
	s.srv = nil
	s.tg = nil
	s.listener = nil
	s.mu.Unlock()

	var err error
	if srv != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), httpGracefulShutdownTimeout)
		err = srv.Shutdown(shutCtx)
		cancel()
		if err != nil {
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			} else if errors.Is(err, context.DeadlineExceeded) {
				// P7-37: a client stalled mid-body (blocked in io.ReadAll(r.Body)) will
				// not unblock on BaseContext cancel. Force-close active connections so
				// handlers exit cleanly and release all snapshots via s.lc.wait().
				closeErr := srv.Close()
				if closeErr != nil && !errors.Is(closeErr, http.ErrServerClosed) && !errors.Is(closeErr, net.ErrClosed) {
					err = closeErr
				} else {
					err = nil
				}
			} else {
				_ = srv.Close()
			}
		}
	}
	if tg != nil {
		tg.Stop()
	}
	return err
}

func (s *HTTPServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.lc.tryEnter() {
		http.Error(w, "server shutting down", http.StatusServiceUnavailable)
		return
	}
	defer s.lc.leave()

	// Anchor the per-request deadline at handler entry (before reading r.Body)
	// so slow bodies consume the same budget as http.Server.WriteTimeout (LUP-65).
	var reqDeadline time.Time
	if s.cfg.RequestTimeout > 0 {
		reqDeadline = time.Now().Add(s.cfg.RequestTimeout)
	}

	// 1. Virtual Host check (spec/08 §3.1: empty Host, "*", or literal IP always pass;
	//    explicit empty HTTPVirtualHosts []string{} rejects non-IP hostnames, P7-18).
	if !s.isAllowedVhost(r.Host) {
		http.Error(w, "invalid host specified", http.StatusForbidden)
		return
	}

	// 2. Non-root paths return 404 Not Found (P7-18).
	if r.URL.Path != "/" && r.URL.Path != "" {
		http.NotFound(w, r)
		return
	}

	// 3. CORS headers & preflight handling (OPTIONS -> 204 No Content, P7-18).
	_ = s.applyCORS(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// 4. Empty GET / health check -> 200 OK (spec/08 §3.1).
	//    P7-33: allow GET/PATCH with JSON body (-> 200) and let HEAD fall through
	//    to Content-Type validation (-> 415); reject PUT/DELETE/other with 405.
	if r.Method == http.MethodGet && r.ContentLength == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}
	switch r.Method {
	case http.MethodPost, http.MethodGet, http.MethodPatch, http.MethodHead:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// 5. Concurrency Gate (256 max concurrent requests) checked STRICTLY BEFORE
	//    Content-Type & reading r.Body -> HTTP 503 + JSON-RPC -32005 (spec/08 §3.1, spec/02 §7, spec/09 §3.8)!
	if !s.gate.TryAcquire() {
		payload := MarshalErrorResponse(nil, ErrCodeLimitExceeded, "too many concurrent requests")
		s.writeJSONResponse(w, r, http.StatusServiceUnavailable, payload)
		return
	}
	defer s.gate.Release()

	// 6. Content-Type enforcement: application/json, application/json-rpc, application/jsonrequest (P7-29).
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		http.Error(w, "unsupported media type: application/json required", http.StatusUnsupportedMediaType)
		return
	}

	// 7. Body size cap (5 MiB) -> HTTP 413 Request Entity Too Large (spec/08 §3.1).
	if r.ContentLength > MaxHTTPBodySize {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxHTTPBodySize+1))
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}
	if len(body) > MaxHTTPBodySize {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}

	// 8. Empty body -> empty 200 OK (P7-18).
	if len(bytes.TrimSpace(body)) == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}

	// 9. Execute JSON-RPC 2.0 single or batch request under a bounded per-request
	//    deadline derived from BOTH r.Context() and server shutdownCtx (P7-24, LUP-65).
	callCtx, cancelCall := s.lc.deriveContextWithDeadline(r.Context(), reqDeadline)
	defer cancelCall()
	respBytes, hasResp := s.dispatcher.HandlePayload(callCtx, body)
	if !hasResp {
		w.WriteHeader(http.StatusOK)
		return
	}
	s.writeJSONResponse(w, r, http.StatusOK, respBytes)
}

func (s *HTTPServer) writeJSONResponse(w http.ResponseWriter, r *http.Request, status int, payload []byte) {
	w.Header().Set("Content-Type", "application/json")
	// P7-31: emit trailing newline on HTTP JSON responses (single, batch, and errors).
	needsNL := len(payload) > 0 && payload[len(payload)-1] != '\n'
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		w.WriteHeader(status)
		gz := gzip.NewWriter(w)
		_, _ = gz.Write(payload)
		if needsNL {
			_, _ = gz.Write([]byte{'\n'})
		}
		_ = gz.Close()
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(payload)
	if needsNL {
		_, _ = w.Write([]byte{'\n'})
	}
}

func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		tok := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
		if strings.EqualFold(tok, "gzip") {
			return true
		}
	}
	return false
}

func (s *HTTPServer) isAllowedVhost(hostHeader string) bool {
	if hostHeader == "" {
		return true
	}
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	// Spec/08 §3.1: literal IPv4 / IPv6 addresses always pass Vhosts!
	if net.ParseIP(host) != nil {
		return true
	}
	for _, allowed := range s.cfg.HTTPVirtualHosts {
		a := strings.TrimSpace(allowed)
		if a == "*" || strings.EqualFold(a, host) {
			return true
		}
	}
	return false
}

func isJSONContentType(ct string) bool {
	if strings.TrimSpace(ct) == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return strings.EqualFold(mediaType, "application/json") ||
		strings.EqualFold(mediaType, "application/json-rpc") ||
		strings.EqualFold(mediaType, "application/jsonrequest")
}

func (s *HTTPServer) applyCORS(w http.ResponseWriter, r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" || len(s.cfg.HTTPCors) == 0 {
		return false
	}
	for _, allowed := range s.cfg.HTTPCors {
		a := strings.TrimSpace(allowed)
		if a == "*" {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Accept, Origin")
			return true
		}
		if strings.EqualFold(a, origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Accept, Origin")
			return true
		}
	}
	return false
}

// Server combines HTTPServer, WSServer, Dispatcher, and SubscriptionManager
// into a single lifecycle-managed RPC stack for internal/node (OWNERSHIP.tsv).
type Server struct {
	cfg            Config
	backend        Backend
	dispatcher     *Dispatcher
	subs           *SubscriptionManager
	httpSrv        *HTTPServer
	wsSrv          *WSServer
	lc             *rpcLifecycle
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc
}

// NewServer builds and registers all enabled JSON-RPC namespaces on Dispatcher,
// wiring both HTTPServer and WSServer + SubscriptionManager.
func NewServer(cfg Config, backend Backend) *Server {
	cfg = cfg.withDefaults()
	disp := NewDispatcher(cfg.MaxBatchCalls, cfg.MaxBatchResponseBytes)
	disp.SetLogger(cfg.Logger)
	subs := NewSubscriptionManager(cfg.MaxSubscriptionsPerConn, cfg.MaxSubscriptions)
	lc := newRPCLifecycle()

	enabled := ParseEnabledNamespaces(cfg.Endpoints)
	registerAllAPIs(disp, &backend, subs, enabled, ledgerAPIOptions{
		publish: newPublishAdmissionLimits(cfg.PublishReorgWaitBudget, cfg.MaxParkedPublishes),
	})

	s := &Server{
		cfg:            cfg,
		backend:        backend,
		dispatcher:     disp,
		subs:           subs,
		lc:             lc,
		shutdownCtx:    lc.ctx,
		shutdownCancel: lc.cancel,
	}
	if cfg.EnableHTTP {
		s.httpSrv = NewHTTPServer(cfg, disp)
		s.httpSrv.attachLifecycle(lc)
	}
	if cfg.EnableWS {
		s.wsSrv = NewWSServer(cfg, disp, subs)
		s.wsSrv.attachLifecycle(lc)
	}
	return s
}

// Dispatcher returns the RPC method dispatcher.
func (s *Server) Dispatcher() *Dispatcher { return s.dispatcher }

// Subscriptions returns the WebSocket SubscriptionManager (which implements
// chain.ChainEventListener and chain.AccountEventListener).
func (s *Server) Subscriptions() *SubscriptionManager { return s.subs }

// HTTPServer returns the underlying HTTPServer (nil if EnableHTTP == false).
func (s *Server) HTTPServer() *HTTPServer { return s.httpSrv }

// WSServer returns the underlying WSServer (nil if EnableWS == false).
func (s *Server) WSServer() *WSServer { return s.wsSrv }

// Start launches enabled HTTP and WS servers and hooks SubscriptionManager
// onto MomentumPool when configured (P7-04: account-block subscriptions fire
// strictly on confirmed momentums via InsertDetailedMomentum, never on
// uncommitted AccountPool admissions).
func (s *Server) Start(ctx context.Context) error {
	if s.backend.MomentumPool != nil {
		s.backend.MomentumPool.RegisterListener(s.subs)
	}
	if s.httpSrv != nil {
		if err := s.httpSrv.Start(ctx); err != nil {
			s.unregisterListeners()
			return err
		}
	}
	if s.wsSrv != nil {
		if err := s.wsSrv.Start(ctx); err != nil {
			if s.httpSrv != nil {
				_ = s.httpSrv.Stop()
			}
			s.unregisterListeners()
			return err
		}
	}
	return nil
}

// Stop gracefully shuts down HTTP and WS servers, cancels the server shutdown
// context so in-flight RPC loops abort immediately, unregisters chain listeners,
// and waits for every active HTTP/WS handler to exit and release its Pebble
// snapshots before returning (P7-24).
func (s *Server) Stop() error {
	s.lc.beginStop()
	s.unregisterListeners()
	var errs []error
	if s.wsSrv != nil {
		if err := s.wsSrv.stopNoWait(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.httpSrv != nil {
		if err := s.httpSrv.stopNoWait(); err != nil {
			errs = append(errs, err)
		}
	}
	s.lc.wait()
	return errors.Join(errs...)
}

func (s *Server) unregisterListeners() {
	if s.backend.MomentumPool != nil {
		s.backend.MomentumPool.UnregisterListener(s.subs)
	}
}
