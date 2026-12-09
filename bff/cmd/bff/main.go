package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/events"
	"github.com/ding-butler/mi-butler/bff/internal/httpapi"
	"github.com/ding-butler/mi-butler/bff/internal/miniredis"
	"github.com/ding-butler/mi-butler/bff/internal/notify"
	"github.com/ding-butler/mi-butler/bff/internal/report"
	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/internal/stream"
	"github.com/ding-butler/mi-butler/bff/migrations"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Printf("[bff] %v", err)
		os.Exit(1)
	}
}

var releaseNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$`)

func run(args []string) error {
	cfg := config.Load()
	if len(args) == 2 && args[0] == "--notify-update" {
		if !releaseNamePattern.MatchString(args[1]) {
			return errors.New("invalid release name")
		}
		options := store.Options{Driver: cfg.DBDriver, Path: cfg.DBPath, DatabaseURL: cfg.DatabaseURL}
		return notify.SendLifecycle(context.Background(), func(ctx context.Context, key string) (string, error) {
			return store.ReadExistingSetting(ctx, options, key)
		}, notify.LifecycleUpdated, args[1])
	}
	cfg.LogStartup(log.Default())
	if err := cfg.Validate(); err != nil {
		log.Printf("[bff] configuration validation FAILED: %v", err)
		return fmt.Errorf("invalid configuration: %w", err)
	}
	log.Printf("[bff] configuration validation OK")
	if len(args) > 0 {
		if len(args) == 1 && args[0] == "--check" {
			return checkStartup(cfg)
		}
		return errors.New("usage: bff [--check | --notify-update release]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 1. Optional embedded RESP server placeholder when external Redis 7 is not provided
	redisAddr := cfg.RedisAddr
	if cfg.EmbeddedRedis {
		srv, err := miniredis.Start(redisAddr)
		if err != nil {
			return fmt.Errorf("embedded Redis listen failed target=%q: %s", config.SafeLogValue("BFF_REDIS_ADDR", redisAddr), store.ConnectionFailureReason(err))
		} else {
			defer srv.Close()
			redisAddr = srv.Addr()
		}
	}

	rdb := redis.NewClient(&redis.Options{
		Addr:                  redisAddr,
		Password:              cfg.RedisPassword,
		DB:                    cfg.RedisDB,
		ContextTimeoutEnabled: true,
	})
	defer rdb.Close()
	redisStarted := time.Now()
	redisCtx, redisCancel := context.WithTimeout(ctx, 5*time.Second)
	redisErr := rdb.Ping(redisCtx).Err()
	redisCancel()
	if redisErr != nil {
		return fmt.Errorf("Redis startup check FAILED target=%q db=%d elapsed=%s: %s", config.SafeLogValue("BFF_REDIS_ADDR", redisAddr), cfg.RedisDB, time.Since(redisStarted).Round(time.Millisecond), store.ConnectionFailureReason(redisErr))
	}
	log.Printf("[bff] Redis startup check OK target=%q db=%d embedded=%t elapsed=%s", config.SafeLogValue("BFF_REDIS_ADDR", redisAddr), cfg.RedisDB, cfg.EmbeddedRedis, time.Since(redisStarted).Round(time.Millisecond))

	// 2. Open the configured SQL store and run migrations
	dbStarted := time.Now()
	migrationSQL := loadMigrationSQL()
	st, err := store.OpenWithOptions(store.Options{Driver: cfg.DBDriver, Path: cfg.DBPath, DatabaseURL: cfg.DatabaseURL}, migrationSQL)
	if err != nil {
		return fmt.Errorf("store init failed driver=%s target=%q elapsed=%s: %w", cfg.DBDriver, databaseLogTarget(cfg), time.Since(dbStarted).Round(time.Millisecond), err)
	}
	defer st.Close()
	log.Printf("[bff] database check OK driver=%s target=%q ping+migrations elapsed=%s", st.Driver(), databaseLogTarget(cfg), time.Since(dbStarted).Round(time.Millisecond))
	initialPasswordHash, err := auth.HashPassword("123456")
	if err != nil {
		return errors.New("administrator credential initialization failed")
	}
	if err := st.EnsureAdminCredential(ctx, cfg.AdminUser, initialPasswordHash); err != nil {
		return fmt.Errorf("administrator credential initialization failed: %w", err)
	}
	adminCredential, err := st.AdminCredential(ctx)
	if err != nil {
		return fmt.Errorf("administrator credential load failed: %w", err)
	}

	// 3. Connect gRPC clients (non-blocking dial, calls use timeouts)
	mediaConn, err := grpc.NewClient(cfg.MediaGRPC,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(serviceUnaryAuth(cfg.MediaServiceTokenValue())),
		grpc.WithStreamInterceptor(serviceStreamAuth(cfg.MediaServiceTokenValue())),
	)
	if err != nil {
		log.Printf("[bff] media gRPC client check FAILED target=%q: invalid gRPC target configuration", config.SafeLogValue("BFF_MEDIA_GRPC", cfg.MediaGRPC))
	} else {
		defer mediaConn.Close()
	}
	var mediaClient mediav1.MediaServiceClient
	if mediaConn != nil {
		mediaClient = mediav1.NewMediaServiceClient(mediaConn)
	}

	analyzerConn, err := grpc.NewClient(cfg.AnalyzerGRPC,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(serviceUnaryAuth(cfg.AnalyzerServiceTokenValue())),
		grpc.WithStreamInterceptor(serviceStreamAuth(cfg.AnalyzerServiceTokenValue())),
	)
	if err != nil {
		log.Printf("[bff] analyzer gRPC client check FAILED target=%q: invalid gRPC target configuration", config.SafeLogValue("BFF_ANALYZER_GRPC", cfg.AnalyzerGRPC))
	} else {
		defer analyzerConn.Close()
	}
	var analyzerClient analyzerv1.AnalyzerServiceClient
	if analyzerConn != nil {
		analyzerClient = analyzerv1.NewAnalyzerServiceClient(analyzerConn)
	}

	// 4. Wire services & background workers
	authMgr := auth.New(cfg.SessionSecret, cfg.LiveTokenSecret, adminCredential.Username, "", cfg.AuthOptional)
	authMgr.SetDatabaseCredential(adminCredential.Username, adminCredential.PasswordHash, adminCredential.Version, adminCredential.MustChangePassword)
	sseHub := events.NewSSEHub()
	ruleEngine := rules.NewDefaultEngine(rdb, st)
	consumer := events.NewConsumer(st, rdb, ruleEngine, mediaClient, sseHub)
	streamMgr := stream.NewManager(st, rdb, mediaClient, analyzerClient)
	notifier := notify.NewWorker(st).WithSnapshotSource(mediaClient, cfg.MediaInternalBase).WithConsolePublicBase(cfg.ConsolePublicBase)
	if cfg.ConsolePublicBase != "" && notify.ConsoleOrigin(cfg.ConsolePublicBase) == "" {
		log.Print("[notify] BFF_CONSOLE_PUBLIC_BASE is invalid; alert links are disabled")
	}
	reporter := report.NewGenerator(st, rdb)

	var workers sync.WaitGroup
	var workersMu sync.Mutex
	acceptingWorkers := true
	startWorker := func(work func(context.Context)) {
		workersMu.Lock()
		defer workersMu.Unlock()
		if !acceptingWorkers || ctx.Err() != nil {
			return
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			work(ctx)
		}()
	}
	// Registered after store/Redis/gRPC cleanup so all users finish before
	// their dependencies close, including on an HTTP listener failure.
	defer func() {
		stop()
		workersMu.Lock()
		acceptingWorkers = false
		workersMu.Unlock()
		workers.Wait()
		log.Printf("[bff] background workers stopped; closing database and clients")
	}()
	startWorker(func(ctx context.Context) {
		// Small delay so media/analyzer can finish binding on simultaneous startup
		timer := time.NewTimer(800 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			streamMgr.BootstrapStreams(ctx)
		}
	})
	startWorker(consumer.Run)
	startWorker(consumer.RunRuleMaterializer)
	startWorker(consumer.RunClipArchiver)
	startWorker(streamMgr.RunLeasePatrol)
	startWorker(streamMgr.RunRetentionCleaner)
	startWorker(notifier.Run)
	startWorker(reporter.RunCron)

	httpSrv := &http.Server{
		Addr:        cfg.HTTPAddr,
		Handler:     httpapi.NewRouter(cfg, st, rdb, authMgr, streamMgr, consumer, sseHub, reporter, mediaClient, analyzerClient, httpapi.WithBackgroundRunner(startWorker), httpapi.WithPatrolWorker()),
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	listener, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("HTTP serve failed target=%q: %s", config.SafeLogValue("BFF_HTTP_ADDR", cfg.HTTPAddr), store.ConnectionFailureReason(err))
	}
	serveErr := make(chan error, 1)
	go func() {
		log.Printf("[bff] HTTP starting listener target=%q", config.SafeLogValue("BFF_HTTP_ADDR", cfg.HTTPAddr))
		if err := httpSrv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()
	startWorker(func(ctx context.Context) {
		_ = notify.SendLifecycle(ctx, st.GetSetting, notify.LifecycleStarted, "")
	})

	var runErr error
	select {
	case <-ctx.Done():
		log.Printf("[bff] shutting down: received cancellation/signal")
	case err := <-serveErr:
		runErr = fmt.Errorf("HTTP serve failed target=%q: %s", config.SafeLogValue("BFF_HTTP_ADDR", cfg.HTTPAddr), store.ConnectionFailureReason(err))
		log.Printf("[bff] shutting down: %v", runErr)
		stop()
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutCtx); err != nil {
		log.Printf("[bff] HTTP shutdown: %v; closing active connections", err)
		_ = httpSrv.Close()
	}
	if runErr == nil {
		_ = notify.SendLifecycle(context.Background(), st.GetSetting, notify.LifecycleStopped, "")
	}
	return runErr
}

func loadMigrationSQL() string {
	return migrations.Schema
}

func serviceContext(ctx context.Context, token string) (context.Context, error) {
	if token == "" {
		return nil, status.Error(codes.Unauthenticated, "internal service credential is not configured")
	}
	// Build service metadata afresh: browser cookies and authorization values
	// must never become credentials for an internal service.
	md := metadata.Pairs("authorization", "Bearer "+token)
	if id := middleware.GetReqID(ctx); id != "" {
		md.Set("x-request-id", id)
	}
	return metadata.NewOutgoingContext(ctx, md), nil
}

func serviceUnaryAuth(token string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) (callErr error) {
		started := time.Now()
		requestID := middleware.GetReqID(ctx)
		defer func() {
			quiet := strings.HasSuffix(method, "/Health") || strings.HasSuffix(method, "/Heartbeat") || strings.HasSuffix(method, "/QuerySegments") || strings.HasSuffix(method, "/SignMediaURL")
			if callErr == nil && quiet && time.Since(started) < 2*time.Second {
				return
			}
			log.Printf("[bff.grpc] request_id=%q method=%q code=%s elapsed_ms=%d", requestID, method, status.Code(callErr), time.Since(started).Milliseconds())
		}()
		ctx, err := serviceContext(ctx, token)
		if err != nil {
			return err
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

func serviceStreamAuth(token string) grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		ctx, err := serviceContext(ctx, token)
		if err != nil {
			return nil, err
		}
		return streamer(ctx, desc, cc, method, opts...)
	}
}
