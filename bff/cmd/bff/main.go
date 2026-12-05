package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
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
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatalf("[bff] invalid configuration: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 1. Optional embedded RESP server placeholder when external Redis 7 is not provided
	redisAddr := cfg.RedisAddr
	if cfg.EmbeddedRedis {
		srv, err := miniredis.Start(redisAddr)
		if err != nil {
			log.Printf("[bff] embedded redis failed on %s (%v), attempting external redis", redisAddr, err)
		} else {
			defer srv.Close()
			redisAddr = srv.Addr()
		}
	}

	rdb := redis.NewClient(&redis.Options{
		Addr:     redisAddr,
		Password: cfg.RedisPassword,
		DB:       cfg.RedisDB,
	})
	defer rdb.Close()
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Printf("[bff] warning: redis ping failed (%v)", err)
	}

	// 2. Open the configured SQL store and run migrations
	migrationSQL := loadMigrationSQL()
	st, err := store.OpenWithOptions(store.Options{Driver: cfg.DBDriver, Path: cfg.DBPath, DatabaseURL: cfg.DatabaseURL}, migrationSQL)
	if err != nil {
		log.Fatalf("[bff] store init failed: %v", err)
	}
	defer st.Close()
	initialPasswordHash, err := auth.HashPassword("123456")
	if err != nil {
		log.Fatalf("[bff] administrator credential initialization failed")
	}
	if err := st.EnsureAdminCredential(ctx, cfg.AdminUser, initialPasswordHash); err != nil {
		log.Fatalf("[bff] administrator credential initialization failed: %v", err)
	}
	adminCredential, err := st.AdminCredential(ctx)
	if err != nil {
		log.Fatalf("[bff] administrator credential load failed: %v", err)
	}

	// 3. Connect gRPC clients (non-blocking dial, calls use timeouts)
	mediaConn, err := grpc.NewClient(cfg.MediaGRPC, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Printf("[bff] media grpc dial warning: %v", err)
	} else {
		defer mediaConn.Close()
	}
	var mediaClient mediav1.MediaServiceClient
	if mediaConn != nil {
		mediaClient = mediav1.NewMediaServiceClient(mediaConn)
	}

	analyzerConn, err := grpc.NewClient(cfg.AnalyzerGRPC, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Printf("[bff] analyzer grpc dial warning: %v", err)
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
	notifier := notify.NewWorker(st)
	reporter := report.NewGenerator(st, rdb)

	go func() {
		// Small delay so media/analyzer can finish binding on simultaneous startup
		time.Sleep(800 * time.Millisecond)
		streamMgr.BootstrapStreams(ctx)
	}()
	go consumer.Run(ctx)
	go consumer.RunClipArchiver(ctx)
	go streamMgr.RunLeasePatrol(ctx)
	go streamMgr.RunRetentionCleaner(ctx)
	go notifier.Run(ctx)
	go reporter.RunCron(ctx)

	httpSrv := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: httpapi.NewRouter(cfg, st, rdb, authMgr, streamMgr, consumer, sseHub, reporter, mediaClient, analyzerClient),
	}

	go func() {
		log.Printf("[bff] HTTP listening on %s", cfg.HTTPAddr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[bff] HTTP serve error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("[bff] shutting down...")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
}

func loadMigrationSQL() string {
	return migrations.Schema
}
