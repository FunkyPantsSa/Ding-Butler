package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/grpcserver"
	"github.com/ding-butler/mi-butler/media/internal/httpserver"
	"github.com/ding-butler/mi-butler/media/internal/miaccount"
	"github.com/ding-butler/mi-butler/media/internal/observability"
	"github.com/ding-butler/mi-butler/media/internal/onvif"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
	"github.com/ding-butler/mi-butler/media/internal/signer"
	"github.com/ding-butler/mi-butler/media/internal/storage"
	"google.golang.org/grpc"
)

func main() {
	checkOnly := flag.Bool("check", false, "validate configuration and check database without starting services or running migrations")
	flag.Parse()
	cfg := config.Load()
	cfg.LogStartup(log.Default())
	if err := cfg.Validate(); err != nil {
		log.Fatalf("[media] configuration validation FAILED: %v", err)
	}
	log.Printf("[media] configuration validation OK")
	if *checkOnly {
		if err := checkStartupDatabase(context.Background(), cfg); err != nil {
			log.Fatalf("[media] startup check FAILED: %v", err)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := checkStartupDatabase(ctx, cfg); err != nil {
		log.Fatalf("[media] startup check FAILED: %v", err)
	}
	// Reserve both listeners before database initialization or background media
	// processes so an invalid/conflicting address cannot leave workers behind.
	grpcLis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		log.Fatalf("[media] gRPC listener check FAILED target=%q: %s", config.SafeStartupValue("MEDIA_GRPC_ADDR", cfg.GRPCAddr), safeListenerError(err))
	}
	defer grpcLis.Close()
	httpLis, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		log.Fatalf("[media] HTTP listener check FAILED target=%q: %s", config.SafeStartupValue("MEDIA_HTTP_ADDR", cfg.HTTPAddr), safeListenerError(err))
	}
	defer httpLis.Close()
	log.Printf("[media] gRPC listener check OK target=%q", config.SafeStartupValue("MEDIA_GRPC_ADDR", cfg.GRPCAddr))
	log.Printf("[media] HTTP listener check OK target=%q", config.SafeStartupValue("MEDIA_HTTP_ADDR", cfg.HTTPAddr))

	rtcCfgPath := filepath.Join(filepath.Dir(cfg.RecordDir), "go2rtc.yaml")
	rtc := go2rtc.NewManager(cfg.Go2RTCBin, cfg.Go2RTCAPI, cfg.InternalRTSPAddr, cfg.WebRTCAddr, rtcCfgPath, cfg.MockFallback)
	rtc.SetWebRTCCandidate(cfg.WebRTCCandidate)
	databaseStarted := time.Now()
	mi, err := miaccount.NewDatabaseManager(miaccount.DatabaseOptions{
		Driver: cfg.DBDriver, Path: cfg.DBPath, DatabaseURL: cfg.DatabaseURL,
		EncryptionKey: cfg.MiCredsKey, LegacyPath: cfg.MiCredsPath,
	})
	if err != nil {
		log.Fatalf("[media] credential database initialization FAILED: driver=%s elapsed=%s: %s", startupDatabaseDriver(cfg.DBDriver), time.Since(databaseStarted).Round(time.Millisecond), safeMediaInitializationError(err))
	}
	defer mi.Close()
	log.Printf("[media] credential database initialized: driver=%s elapsed=%s", startupDatabaseDriver(cfg.DBDriver), time.Since(databaseStarted).Round(time.Millisecond))
	if c, err := mi.LoadCreds(); err == nil && c.UserID != "" && c.PassToken != "" {
		_ = rtc.SetXiaomiAuth(c.UserID, c.PassToken)
	}
	rtc.Start(ctx)
	ptz := onvif.NewClient(cfg.ONVIFBase, cfg.MockFallback)
	sig := signer.New(cfg.SignSecret, cfg.LiveTokenSecret)

	databaseStarted = time.Now()
	rec, err := recorder.NewWithDatabase(recorder.DatabaseOptions{Driver: cfg.DBDriver, Path: cfg.DBPath, DatabaseURL: cfg.DatabaseURL}, cfg.RecordDir, cfg.SnapshotDir, cfg.ClipDir, cfg.SegmentSec, cfg.RetainMinutes, cfg.MockFallback, cfg.FFmpegBin)
	if err != nil {
		log.Fatalf("[media] recording database initialization FAILED: driver=%s elapsed=%s: %s", startupDatabaseDriver(cfg.DBDriver), time.Since(databaseStarted).Round(time.Millisecond), safeMediaInitializationError(err))
	}
	defer rec.Close()
	log.Printf("[media] recording database initialized: driver=%s elapsed=%s", startupDatabaseDriver(cfg.DBDriver), time.Since(databaseStarted).Round(time.Millisecond))
	rec.SetPositionFunc(ptz.Position)
	rec.SetAnalyzerHTTPBase(cfg.AnalyzerHTTPBase)
	rec.SetAnalyzerServiceToken(cfg.AnalyzerServiceToken)

	// Media storage backend: S3 when configured (MEDIA_STORAGE=s3 with
	// bucket+endpoint set, or auto-detected from a non-empty bucket), local disk otherwise.
	s3cfg := storage.S3Config{
		Endpoint:  cfg.MediaS3Endpoint,
		AccessKey: cfg.MediaS3AccessKey,
		SecretKey: cfg.MediaS3SecretKey,
		Bucket:    cfg.MediaS3Bucket,
		Region:    cfg.MediaS3Region,
		Prefix:    cfg.MediaS3Prefix,
		Secure:    cfg.MediaS3Secure,
	}
	stor, err := storage.FromConfig(cfg.RecordDir, cfg.SignSecret, cfg.MediaStorageDriver, s3cfg)
	if err != nil {
		log.Fatalf("[media] storage initialization FAILED target=%q: %s", config.SafeStartupValue("MEDIA_S3_ENDPOINT", cfg.MediaS3Endpoint), safeStorageStartupError(err))
	}
	storDriver := "local"
	if _, isS3 := stor.(*storage.S3Storage); isS3 {
		storDriver = "s3"
	}
	log.Printf("[media] storage driver=%s", storDriver)
	rec.SetStorage(stor)
	rec.SetArchiveRetainDays(cfg.ArchiveRetainDays)
	if err := rec.StartMediaArchiver(ctx); err != nil {
		log.Fatalf("[media] staged media recovery failed reason=%s", observability.ErrorKind(err))
	}
	rec.StartRecordingArchiver(ctx)
	rec.StartRetentionCleaner(ctx)

	grpcSrv := grpc.NewServer(
		grpc.ChainUnaryInterceptor(grpcserver.UnaryRequestLogging(), grpcserver.UnaryServiceAuth(cfg.MediaServiceTokenValue())),
		grpc.StreamInterceptor(grpcserver.StreamServiceAuth(cfg.MediaServiceTokenValue())),
	)
	mediav1.RegisterMediaServiceServer(grpcSrv, grpcserver.New(ctx, cfg, rtc, mi, ptz, rec, sig))

	httpSrv := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: httpserver.NewWithContext(ctx, cfg, rtc, mi, ptz, rec, sig),
	}

	go func() {
		log.Printf("[media] gRPC serving target=%q", config.SafeStartupValue("MEDIA_GRPC_ADDR", cfg.GRPCAddr))
		if err := grpcSrv.Serve(grpcLis); err != nil {
			log.Printf("[media] gRPC serve error: %s", safeListenerError(err))
		}
	}()

	go func() {
		log.Printf("[media] HTTP serving target=%q", config.SafeStartupValue("MEDIA_HTTP_ADDR", cfg.HTTPAddr))
		if err := httpSrv.Serve(httpLis); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[media] HTTP listener check FAILED target=%q: %s", config.SafeStartupValue("MEDIA_HTTP_ADDR", cfg.HTTPAddr), safeListenerError(err))
		}
	}()

	<-ctx.Done()
	log.Printf("[media] shutting down...")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpserver.WaitForQualityProbes(shutCtx, httpSrv.Handler)
	_ = httpSrv.Shutdown(shutCtx)
	grpcSrv.GracefulStop()
}
