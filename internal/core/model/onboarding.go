package model

import "time"

// OnboardingStep is one thing a new user did for the first time, or decided
// about their first steps.
type OnboardingStep string

const (
	// The steps of the list « Premiers pas ». The server sees the first
	// three happen; the browser reports the file.
	OnboardingWorkspace OnboardingStep = "workspace"
	OnboardingModel     OnboardingStep = "model"
	OnboardingMessage   OnboardingStep = "message"
	OnboardingFile      OnboardingStep = "file"
	// OnboardingTour is set once the user ended or skipped the tour of the
	// workspace.
	OnboardingTour OnboardingStep = "tour"
	// OnboardingHidden is set while the user hides the list, and
	// OnboardingRecalled once they asked to see it again: it then stays,
	// even complete, until they hide it.
	OnboardingHidden   OnboardingStep = "hidden"
	OnboardingRecalled OnboardingStep = "recalled"
)

// UserOnboarding records one step of one user. There is one row per step, so
// that two steps done at the same time never overwrite each other.
type UserOnboarding struct {
	UserID string         `gorm:"primaryKey"`
	Step   OnboardingStep `gorm:"primaryKey"`
	At     time.Time
}

// TableName keeps the name singular: the rows are the onboarding of a user.
func (UserOnboarding) TableName() string { return "user_onboarding" }

// SettingExampleTemplate names the workspace template the first steps offer
// as an example.
const SettingExampleTemplate = "example_template"

// SettingGoogleClient holds the OAuth client of the instance at Google, for
// the Drive of the users. Its secret is a reference, or sealed.
const SettingGoogleClient = "google_client"

// InstanceSetting is a setting of the instance an administrator changes
// from the interface and no policy holds.
type InstanceSetting struct {
	Key   string `gorm:"primaryKey"`
	Value string
}
