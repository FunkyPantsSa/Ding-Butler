package store

type PatrolPlan struct {
	StreamID        string           `json:"stream_id"`
	Revision        int64            `json:"revision"`
	Enabled         bool             `json:"enabled"`
	Interval        int              `json:"interval_seconds"`
	Settle          int              `json:"settle_seconds"`
	ComparisonMode  string           `json:"comparison_mode,omitempty"`
	NextAt          int64            `json:"next_at"`
	Home            PatrolPosition   `json:"home"`
	Points          []PatrolPosition `json:"points"`
	DeviceKey       string           `json:"-"`
	ProviderBinding string           `json:"provider_binding"`
	SourceHash      string           `json:"source_binding"`
}

func (p PatrolPlan) FixedReference() bool { return p.ComparisonMode == "fixed" }

type PatrolPosition struct {
	Provider string `json:"provider"`
	Token    string `json:"token"`
	Name     string `json:"name"`
	Version  string `json:"reference_version,omitempty"`
	Region   *BBox  `json:"region,omitempty"`
	Question string `json:"question,omitempty"`
	Reset    bool   `json:"reset_reference,omitempty"`
	ViewRef  string `json:"view_ref,omitempty"`
}

type PatrolRun struct {
	ID          string           `json:"run_id"`
	StreamID    string           `json:"stream_id"`
	Trigger     string           `json:"trigger"`
	Plan        PatrolPlan       `json:"plan"`
	CreatedAt   int64            `json:"created_at"`
	FinishedAt  int64            `json:"finished_at"`
	Phase       string           `json:"phase"`
	ReturnState string           `json:"return_state"`
	Calibration string           `json:"calibration_state"`
	Reason      string           `json:"reason,omitempty"`
	Stop        bool             `json:"stop_requested"`
	Current     int              `json:"current_ordinal"`
	Summary     PatrolRunSummary `json:"summary"`
	Points      []PatrolPoint    `json:"points,omitempty"`
	Epoch       int64            `json:"-"`
	Worker      string           `json:"-"`
}

// PatrolRunSummary counts configured patrol points. The home photo is tracked
// separately by the run's return state.
type PatrolRunSummary struct {
	Captured             int `json:"captured"`
	Changed              int `json:"changed"`
	Unchanged            int `json:"unchanged"`
	References           int `json:"references"`
	Failed               int `json:"failed"`
	Skipped              int `json:"skipped"`
	AwaitingConfirmation int `json:"awaiting_confirmation"`
	Pending              int `json:"pending"`
	ReviewPending        int `json:"review_pending"`
}

func (s *PatrolRunSummary) add(capture, vision, model string, count int) {
	if capture == "captured" {
		s.Captured += count
	}
	switch {
	case capture == "failed" || vision == "unclear":
		s.Failed += count
	case capture == "skipped":
		s.Skipped += count
	case capture == "pending" || vision == "pending":
		s.Pending += count
	case vision == "changed":
		s.Changed += count
	case vision == "unchanged":
		s.Unchanged += count
	case vision == "reference":
		s.References += count
	case vision == "awaiting_confirmation":
		s.AwaitingConfirmation += count
	}
	if model == "pending" {
		s.ReviewPending += count
	}
}

type PatrolFrame struct {
	Source     string `json:"source"`
	Session    string `json:"session"`
	Sequence   int64  `json:"sequence"`
	CapturedAt int64  `json:"captured_at"`
	TimeSource string `json:"time_source"`
	JPEG       []byte `json:"jpeg,omitempty"`
}

type PatrolComparison struct {
	Status        string    `json:"status"`
	Reason        string    `json:"reason,omitempty"`
	Boxes         []BBox    `json:"boxes,omitempty"`
	PreviousBoxes []BBox    `json:"previous_boxes,omitempty"`
	Area          float64   `json:"area_ratio"`
	Version       string    `json:"algorithm_version,omitempty"`
	Transform     []float64 `json:"transform,omitempty"`
	Overlap       *BBox     `json:"overlap,omitempty"`
	Alignment     float64   `json:"alignment,omitempty"`
}

type PatrolModel struct {
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	Answer    string `json:"answer,omitempty"`
	Backend   string `json:"backend,omitempty"`
	QueueMS   int64  `json:"queue_ms,omitempty"`
	RuntimeMS int64  `json:"runtime_ms,omitempty"`
}

type PatrolPoint struct {
	Ordinal         int              `json:"ordinal"`
	Capture         string           `json:"capture_state"`
	Vision          string           `json:"vision_state"`
	ModelState      string           `json:"model_state"`
	ImageRef        string           `json:"image_ref,omitempty"`
	PreviousRef     string           `json:"previous_ref,omitempty"`
	Frame           PatrolFrame      `json:"frame"`
	PreviousAt      int64            `json:"previous_at,omitempty"`
	Reason          string           `json:"reason,omitempty"`
	Comparison      PatrolComparison `json:"comparison"`
	Model           PatrolModel      `json:"model"`
	ModelQueuedAt   int64            `json:"model_queued_at,omitempty"`
	ImageExpired    bool             `json:"image_expired,omitempty"`
	PreviousExpired bool             `json:"previous_expired,omitempty"`
}

func (r PatrolRun) Position(ordinal int) PatrolPosition {
	if ordinal == -1 {
		return r.Plan.Home
	}
	return r.Plan.Points[ordinal]
}

type PatrolWindow struct {
	StreamID string
	Version  int
	Eligible bool
	EndedAt  int64
}
