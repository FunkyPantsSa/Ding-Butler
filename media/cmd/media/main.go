package main

import (
	"context"
	"errors"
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
	"github.com/ding-butler/mi-butler/media/internal/onvif"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
	"github.com/ding-butler/mi-butler/media/internal/signer"
	"github.com/ding-butler/mi-butler/media/internal/storage"
	"google.golang.org/grpc"
)

func main() {
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatalf("[media] invalid configuration: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	rtcCfgPath := filepath.Join(filepath.Dir(cfg.RecordDir), "go2rtc.yaml")
	rtc := go2rtc.NewManager(cfg.Go2RTCBin, cfg.Go2RTCAPI, cfg.InternalRTSPAddr, cfg.WebRTCAddr, rtcCfgPath, cfg.MockFallback)
	mi, err := miaccount.NewDatabaseManager(miaccount.DatabaseOptions{
		Driver: cfg.DBDriver, Path: cfg.DBPath, DatabaseURL: cfg.DatabaseURL,
		EncryptionKey: cfg.MiCredsKey, LegacyPath: cfg.MiCredsPath,
	})
	if err != nil {
		log.Fatalf("[media] Xiaomi credential store init failed: %v", err)
	}
	defer mi.Close()
	if c, err := mi.LoadCreds(); err == nil && c.UserID != "" && c.PassToken != "" {
		_ = rtc.SetXiaomiAuth(c.UserID, c.PassToken)
	}
	rtc.Start(ctx)
	ptz := onvif.NewClient(cfg.ONVIFBase, cfg.MockFallback)
	sig := signer.New(cfg.SignSecret, cfg.LiveTokenSecret)

	rec, err := recorder.NewWithDatabase(recorder.DatabaseOptions{Driver: cfg.DBDriver, Path: cfg.DBPath, DatabaseURL: cfg.DatabaseURL}, cfg.RecordDir, cfg.SnapshotDir, cfg.ClipDir, cfg.SegmentSec, cfg.RetainMinutes, cfg.MockFallback, cfg.FFmpegBin)
	if err != nil {
		log.Fatalf("[media] recorder init failed: %v", err)
	}
	defer rec.Close()
	rec.SetPositionFunc(ptz.Position)
	rec.SetAnalyzerHTTPBase(cfg.AnalyzerHTTPBase)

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
		log.Fatalf("[media] storage init failed: %v", err)
	}
	storDriver := "local"
	if _, isS3 := stor.(*storage.S3Storage); isS3 {
		storDriver = "s3"
	}
	log.Printf("[media] storage driver=%s", storDriver)
	rec.SetStorage(stor)
	rec.StartRetentionCleaner(ctx)

	grpcLis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		log.Fatalf("[media] listen grpc %s: %v", cfg.GRPCAddr, err)
	}
	grpcSrv := grpc.NewServer()
	mediav1.RegisterMediaServiceServer(grpcSrv, grpcserver.New(ctx, cfg, rtc, mi, ptz, rec, sig))

	httpSrv := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: httpserver.New(cfg, rtc, mi, ptz, rec, sig),
	}

	go func() {
		log.Printf("[media] gRPC listening on %s", cfg.GRPCAddr)
		if err := grpcSrv.Serve(grpcLis); err != nil {
			log.Printf("[media] gRPC serve error: %v", err)
		}
	}()

	go func() {
		log.Printf("[media] HTTP listening on %s", cfg.HTTPAddr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[media] HTTP serve error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("[media] shutting down...")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
	grpcSrv.GracefulStop()
}
