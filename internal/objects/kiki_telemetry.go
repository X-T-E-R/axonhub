package objects

import "time"

type KikiTelemetryBreakdownItem struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

type KikiTelemetryEventItem struct {
	ID              int       `json:"id"`
	ProjectID       int       `json:"projectID"`
	APIKeyID        int       `json:"apiKeyID"`
	Cohort          string    `json:"cohort"`
	KikiVersion     string    `json:"kikiVersion"`
	OS              string    `json:"os"`
	Arch            string    `json:"arch"`
	Category        string    `json:"category"`
	Event           string    `json:"event"`
	ErrorCode       string    `json:"errorCode"`
	StatusCode      int       `json:"statusCode"`
	ModelID         string    `json:"modelID"`
	ToolName        string    `json:"toolName"`
	DurationMs      int64     `json:"durationMs"`
	MessageRedacted string    `json:"messageRedacted"`
	CreatedAt       time.Time `json:"createdAt"`
}

type KikiTelemetrySummary struct {
	Hours         int                           `json:"hours"`
	TotalCount    int                           `json:"totalCount"`
	ByErrorCode   []*KikiTelemetryBreakdownItem `json:"byErrorCode"`
	ByModelID     []*KikiTelemetryBreakdownItem `json:"byModelID"`
	ByKikiVersion []*KikiTelemetryBreakdownItem `json:"byKikiVersion"`
	ByCohort      []*KikiTelemetryBreakdownItem `json:"byCohort"`
	RecentEvents  []*KikiTelemetryEventItem     `json:"recentEvents"`
}
