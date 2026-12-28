package http

import (
	"context"
	"errors"
	"log/slog"
	"net"
	stdhttp "net/http"
	"sync"
	"syscall"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/httpdeadline"
	"github.com/weiloon1234/Foundry-Go/internal/httplisten"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/upload"
	"github.com/weiloon1234/Foundry-Go/observability"
)

// Server owns one listener and the synchronous lifetime of each admitted
// handler. It must not be copied or reused after Run. Use Prepare or Module;
// the zero value is invalid. Work launched by a raw handler after it returns,
// including hijacked connections, needs its own application lifecycle owner.
type Server struct {
	config    ServerConfig
	handler   stdhttp.Handler
	logger    *slog.Logger
	managed   bool
	observers []RequestObserver
	proxy     *proxyPolicy
	capture   *capturePolicy
	plain     *plainBindings
	// failureText adds error text to request failure logs (WithFailureText).
	failureText bool

	mu        sync.Mutex
	attempted bool
	address   string
	startErr  error
	ready     chan struct{}
	done      chan struct{}
}

// Prepare validates a standalone server without opening sockets or starting
// goroutines. The supplied logger is local to this server; no global is changed.
func Prepare(handler stdhttp.Handler, config ServerConfig, logger *slog.Logger, options ...ServerOption) (*Server, error) {
	if logger == nil {
		return nil, safeerror.NewFault(fault.Invalid, "HTTP server needs a logger")
	}
	server, err := prepare(handler, config, options...)
	if err != nil {
		return nil, err
	}
	server.logger = logger
	return server, nil
}

func prepare(handler stdhttp.Handler, config ServerConfig, options ...ServerOption) (*Server, error) {
	settings, err := configureServer(options)
	if err != nil {
		return nil, err
	}
	if handler == nil {
		return nil, safeerror.NewFault(fault.Invalid, "HTTP server needs a handler")
	}
	if nilvalue.Is(handler) {
		return nil, safeerror.NewFault(fault.Invalid, "HTTP server needs a non-nil handler")
	}
	if _, _, err := presentationDispatch(handler); err != nil {
		return nil, err
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if err := settings.capture.validateRoutes(handler); err != nil {
		return nil, err
	}
	plain, err := bindPlainSockets(handler, config.ShutdownTimeout)
	if err != nil {
		return nil, err
	}
	return &Server{failureText: settings.failureText, plain: plain, capture: settings.capture, observers: settings.observers, proxy: settings.proxy, handler: handler, config: config.Snapshot(), ready: make(chan struct{}), done: make(chan struct{})}, nil
}

// Ready waits for the one startup attempt and returns the actual bound TCP
// address. It reports binding/cancellation failure instead of inventing an
// address. Readiness records successful binding, not ongoing service health.
func (s *Server) Ready(ctx context.Context) (string, error) {
	if s == nil || s.ready == nil || ctx == nil {
		return "", safeerror.NewFault(fault.Invalid, "HTTP readiness requires a prepared server and context")
	}
	select {
	case <-s.ready:
		return s.address, s.startErr
	default:
	}
	select {
	case <-s.ready:
		return s.address, s.startErr
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Done closes after Run's listener and admitted handlers actually finish. A
// server that has never run is not done. A shutdown deadline cannot kill Go code.
func (s *Server) Done() <-chan struct{} { return s.done }

// Run claims the router's upload pools, removes the temporary uploads that ended
// processes left in its other multipart directories, then binds and serves once until
// cancellation or a listener failure. Normal
// cancellation stops admission, then allows active requests the configured
// shutdown grace. Expiry cancels their contexts and closes ordinary connections,
// but Run still waits for actual handler exit before releasing ownership.
func (s *Server) Run(ctx context.Context) error { return s.run(ctx, nil, false, nil) }

func (s *Server) run(ctx context.Context, logger *slog.Logger, managed bool, shutdown *httplisten.Shutdown) (result error) {
	if s == nil || s.ready == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "HTTP startup requires a prepared server and context")
	}
	s.mu.Lock()
	if s.managed != managed {
		s.mu.Unlock()
		return safeerror.NewFault(fault.Invalid, "application module owns HTTP startup")
	}
	if s.attempted {
		s.mu.Unlock()
		return safeerror.NewFault(fault.Conflict, "HTTP server has already run")
	}
	s.attempted = true
	s.mu.Unlock()
	defer close(s.done)
	if !managed {
		logger = s.logger
	}
	if err := ctx.Err(); err != nil {
		s.completeStart("", err)
		return err
	}
	for _, pool := range uploadPools(s.handler) {
		if err := pool.pool.ClaimExclusive(); err != nil {
			s.completeStart("", err)
			return err
		}
		defer func() { result = safeerror.Join("HTTP upload pool shutdown failed", result, pool.Close()) }()
	}
	for _, directory := range uploadPlacesOf(s.handler).directories {
		if err := upload.RemoveAbandoned(directory, time.Now()); err != nil {
			logger.LogAttrs(ctx, slog.LevelWarn, "temporary upload files of an ended process were not removed", slog.Any("diagnostic", errordiag.Describe(err)))
		}
	}
	listener, err := httplisten.Listen(ctx, s.config.Address)
	if err != nil {
		err = safeerror.WrapFault(fault.Internal, "HTTP listener could not start"+listenReason(s.config.Address, err), err)
		s.completeStart("", err)
		if shutdown != nil && ctx.Err() == nil {
			shutdown.PublishFailure(err)
			return nil
		}
		return err
	}
	if s.plain != nil {
		if recorder := observability.FromContext(ctx); recorder != nil {
			if err := s.plain.listener.RegisterCollector(recorder); err != nil {
				_ = listener.Close()
				s.completeStart("", err)
				return err
			}
		}
		s.plain.warnCrowded(ctx, logger)
	}
	connectionLimit := s.config.MaxConnections
	if connectionLimit == 0 {
		connectionLimit = DefaultServerConfig().MaxConnections
	}
	listener = httpdeadline.NewListener(listener, connectionLimit)

	// Preserve application values but defer request cancellation until the grace
	// expires. Cancelling the kernel should first let active work finish normally.
	requests, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	if s.plain != nil {
		requests = context.WithValue(requests, plainBindingsKey{}, s.plain)
	}
	if s.failureText {
		requests = context.WithValue(requests, failureTextKey{}, true)
	}
	owners := newHandlerLifetime()
	requests = context.WithValue(requests, drainingKey{}, (<-chan struct{})(owners.closing))
	owners.plain = s.plain
	owners.proxy = s.proxy
	owners.capture = s.capture
	server := &stdhttp.Server{
		Handler:           owners.wrap(s.handler, logger, s.config, s.observers...),
		ReadHeaderTimeout: s.config.ReadHeaderTimeout, ReadTimeout: s.config.ReadTimeout,
		WriteTimeout: s.config.WriteTimeout, IdleTimeout: s.config.IdleTimeout,
		MaxHeaderBytes: s.config.MaxHeaderBytes,
		ErrorLog:       slog.NewLogLogger(logger.Handler(), slog.LevelError),
		BaseContext:    func(net.Listener) context.Context { return requests },
		ConnContext:    requestDeadlineContext,
	}
	served := make(chan error, 1)
	go func() {
		failure := server.Serve(listener)
		if s.plain != nil && failure != nil && !errors.Is(failure, stdhttp.ErrServerClosed) {
			failure = safeerror.WrapFault(fault.Internal, "HTTP listener failed", failure)
			if shutdown != nil {
				shutdown.PublishFailure(failure)
				failure = nil
			}
		}
		served <- failure
	}()
	s.completeStart(listener.Addr().String(), nil)

	var serveErr error
	var received bool
	select {
	case serveErr = <-served:
		received = true
	case <-ctx.Done():
	}
	owners.seal()
	grace, stopGrace := context.WithTimeout(context.Background(), s.config.ShutdownTimeout)
	defer stopGrace()
	if s.plain != nil {
		at, _ := grace.Deadline()
		if shutdown != nil {
			budget := shutdown.Deadline()
			if !budget.IsZero() && budget.Before(at) {
				at = budget
			}
			if budget.IsZero() {
				cancelWatch := make(chan struct{})
				joined := make(chan struct{})
				go func() {
					defer close(joined)
					select {
					case <-shutdown.DeadlineSet:
						s.plain.listener.Drain(shutdown.Deadline())
					case <-cancelWatch:
					}
				}()
				defer func() { close(cancelWatch); <-joined }()
			}
		}
		s.plain.listener.Drain(at)
	}
	shutdownErr := server.Shutdown(grace)
	if shutdownErr == nil {
		// The same grace covers handler ownership after hijack, which the
		// standard server no longer sees as an active connection.
		select {
		case <-owners.done:
		case <-grace.Done():
			shutdownErr = grace.Err()
		}
	}
	if shutdownErr != nil {
		// The connections close before the requests are canceled: a handler that returns because
		// of the cancellation would end its response normally, and a cut stream would look complete.
		closeErr := server.Close()
		cancel()
		code := fault.Internal
		if errors.Is(shutdownErr, context.DeadlineExceeded) {
			code = fault.Timeout
		}
		shutdownErr = safeerror.Join("operation failed", safeerror.WrapFault(code, "HTTP shutdown grace did not complete", shutdownErr), closeErr)
	}
	// Shutdown ignores hijacked connections. The admitted handler itself may
	// still be running, so its ownership is tracked independently of net/http.
	<-owners.done
	if !received {
		serveErr = <-served
	}
	if errors.Is(serveErr, stdhttp.ErrServerClosed) {
		serveErr = nil
	}
	return safeerror.Join("operation failed", ctx.Err(), serveErr, shutdownErr)
}

// listenReason says which address cannot be used, why when the cause is known, and which
// setting holds it. The system's text stays private.
func listenReason(address string, err error) string {
	reason := "; check"
	var unresolved *net.DNSError
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		reason = ": the address is already in use; stop the other process or change"
	case errors.Is(err, syscall.EACCES):
		reason = ": the process may not use this port; change"
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		reason = ": this machine does not have the address; change"
	case errors.As(err, &unresolved):
		reason = ": the host name cannot be resolved; change"
	}
	return " on " + address + reason + " http.server.address (realtime.http.address for a separate realtime listener)"
}

func (s *Server) completeStart(address string, err error) {
	s.address, s.startErr = address, err
	close(s.ready)
}
