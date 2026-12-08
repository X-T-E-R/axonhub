package objects

import "time"

// Portal DTOs contain no Ent edges, routing credentials or upstream evidence.
type PortalIdentity struct {
	ID             int    `json:"id"`
	Email          string `json:"email"`
	FirstName      string `json:"firstName"`
	LastName       string `json:"lastName"`
	PreferLanguage string `json:"preferLanguage"`
	AccessMode     string `json:"accessMode"`
	Avatar         string `json:"avatar"`
	HasPassword    bool   `json:"hasPassword"`
	Cohort         string `json:"cohort"`
}
type PortalGroup struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Callable bool   `json:"callable"`
	Member   bool   `json:"member"`
}
type PortalDocument struct {
	Slug      string `json:"slug"`
	Title     string `json:"title"`
	Markdown  string `json:"markdown"`
	Published bool   `json:"published"`
	Pinned    bool   `json:"pinned"`
	Order     int    `json:"order"`
}
type PortalModelSeriesRule struct {
	Slug           string   `json:"slug"`
	Title          string   `json:"title"`
	Subtitle       string   `json:"subtitle"`
	Badge          string   `json:"badge"`
	ModelPatterns  []string `json:"modelPatterns"`
	WhenToUse      string   `json:"whenToUse"`
	ExpectedQuota  string   `json:"expectedQuota"`
	StatusOverride string   `json:"statusOverride"`
	Published      bool     `json:"published"`
	Order          int      `json:"order"`
}
type PortalDownloadLink struct {
	Platform string `json:"platform"`
	Label    string `json:"label"`
	URL      string `json:"url"`
	Note     string `json:"note"`
}
type PortalOnboardingStep struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Code        string `json:"code"`
}
type PortalOnboardingSettings struct {
	HeroTitle       string                  `json:"heroTitle"`
	HeroSubtitle    string                  `json:"heroSubtitle"`
	Downloads       []*PortalDownloadLink   `json:"downloads"`
	QuickstartSteps []*PortalOnboardingStep `json:"quickstartSteps"`
	WechatSteps     []*PortalOnboardingStep `json:"wechatSteps"`
	SkillsHint      string                  `json:"skillsHint"`
}
type PortalSettings struct {
	Announcements              []*PortalDocument         `json:"announcements"`
	Guides                     []*PortalDocument         `json:"guides"`
	ModelSeries                []*PortalModelSeriesRule  `json:"modelSeries"`
	AutoIncludeUnmatchedModels bool                      `json:"autoIncludeUnmatchedModels"`
	Onboarding                 *PortalOnboardingSettings `json:"onboarding"`
}
type PortalSettingsInput struct {
	Announcements              []*PortalDocument         `json:"announcements"`
	Guides                     []*PortalDocument         `json:"guides"`
	ModelSeries                []*PortalModelSeriesRule  `json:"modelSeries,omitempty"`
	AutoIncludeUnmatchedModels *bool                     `json:"autoIncludeUnmatchedModels,omitempty"`
	Onboarding                 *PortalOnboardingSettings `json:"onboarding,omitempty"`
}
type PortalSubscriptionView struct {
	SubscriptionURL string    `json:"subscriptionURL"`
	KikiSchemeURL   string    `json:"kikiSchemeURL"`
	CLICommand      string    `json:"cliCommand"`
	MaskedKey       string    `json:"maskedKey"`
	KeyID           int       `json:"keyID"`
	Cohort          string    `json:"cohort"`
	UpdatedAt       time.Time `json:"updatedAt"`
}
type PortalQuotaWindow struct {
	Key              string     `json:"key"`
	Label            string     `json:"label"`
	UsageRatio       float64    `json:"usageRatio"`
	RemainingPercent float64    `json:"remainingPercent"`
	ResetAt          *time.Time `json:"resetAt,omitempty"`
}
type PortalSeriesQuota struct {
	Slug           string               `json:"slug"`
	Title          string               `json:"title"`
	Subtitle       string               `json:"subtitle"`
	Badge          string               `json:"badge"`
	Models         []string             `json:"models"`
	APIFormats     []string             `json:"apiFormats"`
	WhenToUse      string               `json:"whenToUse"`
	ExpectedQuota  string               `json:"expectedQuota"`
	Availability   string               `json:"availability"`
	AutoDiscovered bool                 `json:"autoDiscovered"`
	Windows        []*PortalQuotaWindow `json:"windows"`
	NextResetAt    *time.Time           `json:"nextResetAt,omitempty"`
	UpdatedAt      *time.Time           `json:"updatedAt,omitempty"`
}
type PortalSkillItem struct {
	Slug            string   `json:"slug"`
	Name            string   `json:"name"`
	Category        string   `json:"category"`
	Summary         string   `json:"summary"`
	Tags            []string `json:"tags"`
	Version         string   `json:"version"`
	SHA256          string   `json:"sha256"`
	SizeBytes       int64    `json:"sizeBytes"`
	DownloadURL     string   `json:"downloadURL"`
	AIInstallPrompt string   `json:"aiInstallPrompt"`
}
type PortalKey struct {
	ID         int            `json:"id"`
	ProjectID  int            `json:"projectID"`
	Name       string         `json:"name"`
	MaskedKey  string         `json:"maskedKey"`
	Status     string         `json:"status"`
	ModelIDs   []string       `json:"modelIDs"`
	AllowedIPs []string       `json:"allowedIPs"`
	CreatedAt  time.Time      `json:"createdAt"`
	Quotas     []*PortalQuota `json:"quotas"`
}
type PortalQuota struct {
	ProfileName  string     `json:"profileName"`
	Active       bool       `json:"active"`
	Requests     *int64     `json:"requests"`
	TotalTokens  *int64     `json:"totalTokens"`
	Cost         *string    `json:"cost"`
	UsedRequests int64      `json:"usedRequests"`
	UsedTokens   int64      `json:"usedTokens"`
	UsedCost     string     `json:"usedCost"`
	Start        *time.Time `json:"start"`
	End          *time.Time `json:"end"`
}
type PortalPersonalModelQuota struct {
	KeyID            int        `json:"keyID"`
	KeyName          string     `json:"keyName"`
	Label            string     `json:"label"`
	Mode             string     `json:"mode"`
	ModelIDs         []string   `json:"modelIDs"`
	ExcludedModelIDs []string   `json:"excludedModelIDs"`
	Requests         *int64     `json:"requests"`
	TotalTokens    *int64     `json:"totalTokens"`
	Cost           *string    `json:"cost"`
	UsedRequests   int64      `json:"usedRequests"`
	UsedTokens     int64      `json:"usedTokens"`
	UsedCost       string     `json:"usedCost"`
	PeriodType     string     `json:"periodType"`
	PeriodUnit     string     `json:"periodUnit"`
	PeriodValue    *int64     `json:"periodValue"`
	WindowStart    *time.Time `json:"windowStart"`
	ResetAt        *time.Time `json:"resetAt"`
	BoostExpiresAt *time.Time `json:"boostExpiresAt"`
}
type PortalKeyInput struct {
	Name       string   `json:"name"`
	ModelIDs   []string `json:"modelIDs"`
	AllowedIPs []string `json:"allowedIPs"`
}
type PortalKeyPage struct {
	Items      []*PortalKey `json:"items"`
	TotalCount int          `json:"totalCount"`
	NextCursor *int         `json:"nextCursor"`
}
type PortalModel struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Type            string   `json:"type"`
	Developer       string   `json:"developer"`
	Icon            string   `json:"icon"`
	Remark          *string  `json:"remark"`
	Vision          bool     `json:"vision"`
	ToolCall        bool     `json:"toolCall"`
	Reasoning       bool     `json:"reasoning"`
	ContextLength   *int     `json:"contextLength"`
	MaxOutputTokens *int     `json:"maxOutputTokens"`
	InputPrice      *float64 `json:"inputPrice"`
	OutputPrice     *float64 `json:"outputPrice"`
	APIFormats      []string `json:"apiFormats"`
}

// PortalModelChannel exposes only the authorized channel's display identity.
// Route configuration, provider URLs and credentials stay on the server.
type PortalModelChannel struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Models []*PortalModel `json:"models"`
}
type PortalModelUsage struct {
	ModelID      string   `json:"modelID"`
	UsageCount   int      `json:"usageCount"`
	InputTokens  int64    `json:"inputTokens"`
	OutputTokens int64    `json:"outputTokens"`
	CachedTokens int64    `json:"cachedTokens"`
	TotalTokens  int64    `json:"totalTokens"`
	PricedCount  int      `json:"pricedCount"`
	Cost         *float64 `json:"cost"`
}
type PortalDayUsage struct {
	Day         string `json:"day"`
	TotalTokens int64  `json:"totalTokens"`
}
type PortalRequest struct {
	ID            int       `json:"id"`
	CreatedAt     time.Time `json:"createdAt"`
	Status        string    `json:"status"`
	ModelID       string    `json:"modelID"`
	UsageReported bool      `json:"usageReported"`
	TotalTokens   *int64    `json:"totalTokens"`
	Cost          *float64  `json:"cost"`
}
type PortalDashboard struct {
	Requests           int                 `json:"requests"`
	SuccessfulRequests int                 `json:"successfulRequests"`
	UsageCount         int                 `json:"usageCount"`
	InputTokens        int64               `json:"inputTokens"`
	OutputTokens       int64               `json:"outputTokens"`
	CachedTokens       int64               `json:"cachedTokens"`
	TotalTokens        int64               `json:"totalTokens"`
	PricedCount        int                 `json:"pricedCount"`
	Cost               *float64            `json:"cost"`
	Models             []*PortalModelUsage `json:"models"`
	Days               []*PortalDayUsage   `json:"days"`
	RecentRequests     []*PortalRequest    `json:"recentRequests"`
}
