package port

import (
	"context"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
)

// OnboardingStore keeps the first steps of the users, and the settings of
// the instance they depend on.
type OnboardingStore interface {
	// OnboardingSteps returns the steps a user did, with their dates.
	OnboardingSteps(ctx context.Context, userID string) (map[model.OnboardingStep]time.Time, error)
	// AddOnboardingStep records a step. A step already there keeps its date.
	AddOnboardingStep(ctx context.Context, userID string, step model.OnboardingStep, at time.Time) error
	// SwapOnboardingStep records a step and forgets another, together.
	SwapOnboardingStep(ctx context.Context, userID string, add, remove model.OnboardingStep, at time.Time) error
	// RemoveOnboardingSteps forgets the given steps of a user, or all of
	// them when none is given.
	RemoveOnboardingSteps(ctx context.Context, userID string, steps ...model.OnboardingStep) error

	// InstanceSetting returns the value of a setting, "" when it is not set.
	InstanceSetting(ctx context.Context, key string) (string, error)
	SaveInstanceSetting(ctx context.Context, key, value string) error
}
