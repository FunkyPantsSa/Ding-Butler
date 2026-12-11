package grpcserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	commonv1 "github.com/ding-butler/mi-butler/api/gen/go/common/v1"
	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/ding-butler/mi-butler/media/internal/miaccount"
	"github.com/ding-butler/mi-butler/media/internal/onvif"
	"github.com/ding-butler/mi-butler/media/internal/ptzcontrol"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
	"github.com/ding-butler/mi-butler/media/internal/signer"
	"github.com/ding-butler/mi-butler/media/internal/storage"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Server struct {
	mediav1.UnimplementedMediaServiceServer
	cfg       config.Config
	rtc       *go2rtc.Manager
	mi        *miaccount.Manager
	ptz       *onvif.Client
	rec       *recorder.Recorder
	sig       *signer.Signer
	startedAt time.Time
	rootCtx   context.Context
}

func New(rootCtx context.Context, cfg config.Config, rtc *go2rtc.Manager, mi *miaccount.Manager, ptz *onvif.Client, rec *recorder.Recorder, sig *signer.Signer) *Server {
	return &Server{
		cfg:       cfg,
		rtc:       rtc,
		mi:        mi,
		ptz:       ptz,
		rec:       rec,
		sig:       sig,
		startedAt: time.Now(),
		rootCtx:   rootCtx,
	}
}

func (s *Server) EnsureStream(ctx context.Context, req *mediav1.EnsureStreamRequest) (*mediav1.StreamInfo, error) {
	if !mediapath.ValidStreamID(req.StreamId) {
		return nil, status.Error(codes.InvalidArgument, "invalid stream ID")
	}
	resolvedSrc, miMock := s.mi.ResolveStreamURL(req.MiDeviceId, req.SourceUrl)
	spec, err := s.rtc.UpsertStream(req.StreamId, resolvedSrc)
	if err != nil {
		return nil, err
	}
	mockMode := spec.MockMode || miMock
	internalRTSP := s.rtc.InternalRTSPURL(req.StreamId)
	advertisedRTSP := internalRTSP
	if !mockMode && s.cfg.AdvertisedRTSPBase != "" && (strings.HasPrefix(internalRTSP, "rtsp://") || strings.HasPrefix(internalRTSP, "rtsps://")) {
		base, err := url.Parse(s.cfg.AdvertisedRTSPBase)
		if err != nil || base.Host == "" || (base.Scheme != "rtsp" && base.Scheme != "rtsps") {
			return nil, status.Error(codes.Internal, "invalid advertised RTSP base")
		}
		advertisedRTSP = base.JoinPath(req.StreamId).String()
	}
	s.rec.SetGo2RTC(s.rtc.APIBaseURL(), s.rtc.HasBinary())
	// The relay URL stays the same when Xiaomi quality/source changes. Existing
	// consumers can remain attached to go2rtc's old producer after an API PUT,
	// so force only this recorder connection to reopen at the updated source.
	if spec.SourceChanged {
		s.rec.StopStream(req.StreamId)
	}
	s.rec.EnsureStream(s.rootCtx, req.StreamId, internalRTSP, mockMode)
	return &mediav1.StreamInfo{
		StreamId:        req.StreamId,
		InternalRtspUrl: advertisedRTSP,
		WebrtcUrl:       fmt.Sprintf("%s/webrtc?src=%s", s.cfg.PublicBaseURL, req.StreamId),
		HlsUrl:          fmt.Sprintf("%s/live/mjpeg?stream_id=%s", s.cfg.PublicBaseURL, req.StreamId),
		Active:          true,
		MockMode:        mockMode,
	}, nil
}

func (s *Server) RemoveStream(ctx context.Context, req *mediav1.RemoveStreamRequest) (*commonv1.Empty, error) {
	_ = s.rtc.RemoveStream(req.StreamId)
	s.rec.StopStream(req.StreamId)
	return &commonv1.Empty{}, nil
}

func (s *Server) PTZ(ctx context.Context, req *mediav1.PTZRequest) (*mediav1.PTZAck, error) {
	if s.ptz == nil || s.rtc == nil {
		return &mediav1.PTZAck{Message: "PTZ unavailable"}, nil
	}
	spec, _ := s.rtc.RegisteredStream(req.StreamId)
	device := ptzcontrol.Device(spec.RequestedSource, req.StreamId)
	var manualEpoch int64
	if s.rec != nil && strings.HasPrefix(device, "xiaomi:") {
		switch req.GetCommand() {
		case "left", "right", "up", "down", "home", "stop", "preset", "set_preset":
			var err error
			manualEpoch, err = s.rec.TakeOverPatrol(ctx, device)
			if err != nil {
				return nil, status.Error(codes.Unavailable, "PTZ ownership unavailable")
			}
			defer s.rec.ReleaseManualPatrol(ctx, device, manualEpoch)
		}
	}
	unlock, err := ptzcontrol.Lock(ctx, device)
	if err != nil {
		return nil, status.Error(codes.Canceled, "PTZ request canceled")
	}
	defer unlock()
	if manualEpoch != 0 && !s.rec.ManualPatrolAllowed(ctx, device, manualEpoch) {
		return &mediav1.PTZAck{Message: "PTZ ownership changed"}, nil
	}
	ok, msg := s.ptz.Move(ctx, req.StreamId, req.Command, req.PresetId, float64(req.DurationSec), float64(req.Speed))
	if ok {
		// Force go2rtc to re-pull the stream after a successful PTZ move so the
		// client gets fresh keyframes (avoids H265 blockiness/artifacts). Async:
		// ReloadStream carries its own 3s timeout and must not block the response.
		go s.rtc.ReloadStream(req.StreamId)
	}
	log.Printf("[media] PTZ completed stream_id=%q ok=%t", safeLogStreamID(req.StreamId), ok)
	return &mediav1.PTZAck{Ok: ok, Message: msg}, nil
}

func safeLogStreamID(value string) string {
	if len(value) <= 128 && mediapath.ValidStreamID(value) {
		return value
	}
	return "invalid"
}

func (s *Server) GetSnapshot(ctx context.Context, req *mediav1.GetSnapshotRequest) (*mediav1.SnapshotAck, error) {
	var purpose recorder.SnapshotPurpose
	switch req.Purpose {
	case mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_UNSPECIFIED:
		purpose = recorder.SnapshotDefault
	case mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_CALIBRATION:
		purpose = recorder.SnapshotCalibration
	case mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_EVENT, mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_RECORDED_PREVIEW:
		purpose = recorder.SnapshotEvent
	default:
		return nil, status.Error(codes.InvalidArgument, "unknown snapshot purpose")
	}
	preview := req.Purpose == mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_RECORDED_PREVIEW
	if wallMS := req.GetRecordedWallTimeMs(); wallMS != 0 || preview {
		if purpose != recorder.SnapshotEvent || wallMS <= 0 || req.GetIncludeDetectionBoxes() || req.GetAnalysisEventId() != "" {
			return nil, status.Error(codes.InvalidArgument, "invalid recorded event snapshot request")
		}
		ack := &mediav1.SnapshotAck{WallTimeMs: wallMS}
		var err error
		if preview {
			ack.PreviewJpeg, err = s.rec.RecordedSnapshotPreview(ctx, req.GetStreamId(), wallMS)
		} else {
			ack.Path, err = s.rec.CaptureRecordedEventSnapshot(ctx, req.GetStreamId(), wallMS)
		}
		if errors.Is(err, recorder.ErrClipRecordingUnavailable) {
			return nil, status.Error(codes.NotFound, "no recording at the event time")
		}
		if err != nil {
			return nil, status.Error(codes.Unavailable, "could not extract recorded snapshot")
		}
		return ack, nil
	}
	if eventID := req.GetAnalysisEventId(); eventID != "" {
		if purpose != recorder.SnapshotEvent || req.GetIncludeDetectionBoxes() {
			return nil, status.Error(codes.InvalidArgument, "invalid analyzed event snapshot request")
		}
		path, err := s.rec.CaptureAnalysisSnapshot(ctx, req.GetStreamId(), eventID, req.GetPts())
		if err == nil {
			return &mediav1.SnapshotAck{Path: path, WallTimeMs: req.GetPts(), Pts: req.GetPts(), AnalysisFrame: true}, nil
		}
		if !errors.Is(err, recorder.ErrAnalysisFrameUnavailable) {
			return nil, status.Error(codes.Unavailable, "could not save analyzed event snapshot")
		}
	}
	if purpose == recorder.SnapshotEvent && req.GetIncludeDetectionBoxes() {
		if raw, annotated, wallMS, err := s.rec.CaptureEventSnapshotWithBoxes(ctx, req.StreamId); err == nil {
			return &mediav1.SnapshotAck{Path: raw, AnnotatedPath: annotated, WallTimeMs: wallMS, Pts: req.Pts}, nil
		}
	}
	relPath, wallMS, err := s.rec.GetSnapshotForPurpose(ctx, req.StreamId, req.Pts, purpose)
	if err != nil {
		return nil, err
	}
	return &mediav1.SnapshotAck{
		Path:       relPath,
		WallTimeMs: wallMS,
		Pts:        req.Pts,
	}, nil
}

func (s *Server) ExportClip(ctx context.Context, req *mediav1.ExportClipRequest) (*mediav1.ClipAck, error) {
	clip, err := s.rec.ExportClipWithTiming(ctx, req.StreamId, req.StartPts, req.EndPts, req.PreMs, req.PostMs)
	if err != nil {
		if errors.Is(err, recorder.ErrClipRecordingUnavailable) {
			return nil, status.Error(codes.FailedPrecondition, err.Error())
		}
		return nil, err
	}
	return &mediav1.ClipAck{
		ClipId:      clip.ClipID,
		Path:        clip.Path,
		ReadyAtMs:   clip.ReadyAtMS,
		StartWallMs: clip.StartWallMS,
		EndWallMs:   clip.EndWallMS,
	}, nil
}

func (s *Server) QuerySegments(ctx context.Context, req *mediav1.QuerySegmentsRequest) (*mediav1.SegmentList, error) {
	segs, err := s.rec.QuerySegments(req.StreamId, req.FromWallMs, req.ToWallMs)
	if err != nil {
		return nil, err
	}
	out := make([]*mediav1.SegmentInfo, 0, len(segs))
	for _, seg := range segs {
		out = append(out, &mediav1.SegmentInfo{
			SegmentId:   seg.SegmentID,
			StreamId:    seg.StreamID,
			Path:        seg.Path,
			StartPts:    seg.StartPTS,
			EndPts:      seg.EndPTS,
			StartWallMs: seg.StartWallMS,
			EndWallMs:   seg.EndWallMS,
			Codec:       seg.Codec,
		})
	}
	return &mediav1.SegmentList{Segments: out}, nil
}

func (s *Server) SignMediaURL(ctx context.Context, req *mediav1.SignMediaURLRequest) (*mediav1.SignedURL, error) {
	if !mediapath.Valid(req.Path) {
		return nil, status.Error(codes.InvalidArgument, "invalid media path")
	}
	ttl := req.TtlSeconds
	// A segment is served from its confirmed archive, or its local spool while
	// upload is pending. Never assume S3 contains a newly indexed recording.
	if s.rec != nil {
		u, exp, recording, err := s.rec.RecordingURL(ctx, req.Path, req.TtlSeconds)
		if err != nil {
			return nil, status.Error(codes.Unavailable, "recording storage unavailable")
		}
		if recording && u != "" {
			return &mediav1.SignedURL{Url: u, ExpiresAtMs: exp}, nil
		}
		if st := s.rec.Storage(); st != nil && !recording {
			var u string
			var exp int64
			var ok bool
			if s3, remote := st.(*storage.S3Storage); remote {
				tracked, confirmed, err := s.rec.StagedMediaState(ctx, req.Path, s3.RecordingStorageID())
				if err != nil {
					return nil, status.Error(codes.Unavailable, "media archive state unavailable")
				}
				switch {
				case confirmed:
					u, exp, ok = s3.SignURL(req.Path, ttl)
					if !ok {
						return nil, status.Error(codes.Unavailable, "archived media unavailable")
					}
				case tracked:
					if !s.rec.HasLocalMedia(req.Path) {
						return nil, status.Error(codes.Unavailable, "staged media unavailable")
					}
					ttl = min(ttl, recorder.MediaStagingLinkTTLSeconds)
				case s.rec.HasLocalMedia(req.Path):
					checkCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
					u, exp, ok = s3.SignExistingURL(checkCtx, req.Path, ttl)
					cancel()
					if storage.IsArchivableMedia(req.Path) {
						ttl = min(ttl, recorder.MediaStagingLinkTTLSeconds)
					}
				default:
					u, exp, ok = st.SignURL(req.Path, ttl)
				}
			} else {
				u, exp, ok = st.SignURL(req.Path, req.TtlSeconds)
			}
			if ok {
				// LocalStorage returns a relative /files/... URL; prepend the
				// public base URL exactly like the legacy path does.
				if strings.HasPrefix(u, "/") {
					u = s.cfg.PublicBaseURL + u
				}
				return &mediav1.SignedURL{Url: u, ExpiresAtMs: exp}, nil
			}
		}
	}
	relURL, exp := s.sig.SignPath(req.Path, ttl)
	return &mediav1.SignedURL{
		Url:         s.cfg.PublicBaseURL + relURL,
		ExpiresAtMs: exp,
	}, nil
}

func (s *Server) Health(ctx context.Context, _ *commonv1.Empty) (*commonv1.HealthAck, error) {
	mode := "mock"
	if s.rtc.IsRunning() {
		mode = "go2rtc"
	}
	recordingStreams, err := json.Marshal(s.rec.ActiveStreamIDs())
	if err != nil {
		return nil, status.Error(codes.Internal, "could not encode active recording streams")
	}
	return &commonv1.HealthAck{
		Status:     "ok",
		Service:    "media",
		InstanceId: "media-1",
		UptimeSec:  int64(time.Since(s.startedAt).Seconds()),
		Details: map[string]string{
			"mode":              mode,
			"has_go2rtc":        fmt.Sprintf("%v", s.rtc.HasBinary()),
			"has_ffmpeg":        fmt.Sprintf("%v", s.rec.HasFFmpeg()),
			"streams":           fmt.Sprintf("%d", len(s.rtc.Streams())),
			"recording_streams": string(recordingStreams),
		},
	}, nil
}
