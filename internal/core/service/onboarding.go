package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// Onboarding follows the first steps of each user: what they already did,
// whether they saw the tour of the workspace, and whether they hid the list.
type Onboarding struct {
	Store port.OnboardingStore
	Now   func() time.Time
}

func (o *Onboarding) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}

	return time.Now()
}

// Did records a step the server saw. A failure is logged and goes no
// further: the action of the user succeeded, and must not fail for a list to
// tick. It does nothing on a nil Onboarding.
func (o *Onboarding) Did(ctx context.Context, userID string, step model.OnboardingStep) {
	if o == nil {
		return
	}

	if err := o.Store.AddOnboardingStep(context.WithoutCancel(ctx), userID, step, o.now()); err != nil {
		slog.WarnContext(ctx, "could not record a first step", slog.String("step", string(step)), slog.Any("error", err))
	}
}

// Report records a step only the browser sees: a file opened, or the tour
// ended. Any other is ErrInvalid.
func (o *Onboarding) Report(ctx context.Context, userID string, step model.OnboardingStep) error {
	if step != model.OnboardingFile && step != model.OnboardingTour {
		return errors.Wrap(port.ErrInvalid, "onboarding step")
	}

	return errors.WithStack(o.Store.AddOnboardingStep(ctx, userID, step, o.now()))
}

// Steps returns what a user did.
func (o *Onboarding) Steps(ctx context.Context, userID string) (map[model.OnboardingStep]time.Time, error) {
	steps, err := o.Store.OnboardingSteps(ctx, userID)

	return steps, errors.WithStack(err)
}

// Hide puts the list away until the user asks for it.
func (o *Onboarding) Hide(ctx context.Context, userID string) error {
	if err := o.Store.AddOnboardingStep(ctx, userID, model.OnboardingHidden, o.now()); err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(o.Store.RemoveOnboardingSteps(ctx, userID, model.OnboardingRecalled))
}

// Recall brings the list back, even when all is done.
func (o *Onboarding) Recall(ctx context.Context, userID string) error {
	if err := o.Store.AddOnboardingStep(ctx, userID, model.OnboardingRecalled, o.now()); err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(o.Store.RemoveOnboardingSteps(ctx, userID, model.OnboardingHidden))
}

// Reset forgets everything: the user starts over as on their first sign-in.
func (o *Onboarding) Reset(ctx context.Context, userID string) error {
	return errors.WithStack(o.Store.RemoveOnboardingSteps(ctx, userID))
}

// ExampleTemplate returns the key of the template offered as an example, ""
// for none.
func (o *Onboarding) ExampleTemplate(ctx context.Context) (string, error) {
	key, err := o.Store.InstanceSetting(ctx, model.SettingExampleTemplate)

	return key, errors.WithStack(err)
}

// SetExampleTemplate changes that template. An empty key offers none.
func (o *Onboarding) SetExampleTemplate(ctx context.Context, key string) error {
	return errors.WithStack(o.Store.SaveInstanceSetting(ctx, model.SettingExampleTemplate, key))
}
