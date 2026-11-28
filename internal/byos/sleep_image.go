package byos

import (
	"context"
	"errors"
	"time"

	api "github.com/dayflower/arprt/api/v1alpha1"
	"github.com/dayflower/arprt/internal/artifact"
	"github.com/dayflower/arprt/internal/assignment"
	"github.com/dayflower/arprt/internal/imageprocessing"
	"github.com/dayflower/arprt/internal/observe"
	"github.com/dayflower/arprt/internal/screen"
)

func (s *Server) sleepImage(ctx context.Context, d *api.ArprtDevice, observed observedDisplay, end time.Time, token string) (DisplayResponse, error) {
	hold := DisplayResponse{}
	if observed.targetErr != nil {
		return hold, nil
	}
	record, err := s.Repository.Delivery(ctx, string(d.UID))
	if err != nil || record.Overlay == nil || record.DeviceUID != string(d.UID) ||
		record.Target != observed.target || !artifact.EqualCycle(record.Cycle, d.Status.ScreenCycle) {
		return hold, nil
	}
	eligible, err := (assignment.Explicit{Reader: s.Reader}).Eligible(ctx, d)
	if err != nil || eligible.Fingerprint != record.Assignment {
		return hold, nil
	}
	var assigned *api.ArprtScreen
	for _, entry := range eligible.Entries {
		if entry.Screen.Name == record.ScreenName && string(entry.Screen.UID) == record.ScreenUID &&
			(record.Cycle == nil || entry.Index == record.Cycle.EntryIndex) {
			assigned = entry.Screen
			break
		}
	}
	if assigned == nil || assigned.Spec.Overlay == nil || !assigned.Spec.Overlay.Enabled || !assigned.Spec.Overlay.ShowSleepState {
		return hold, nil
	}
	revision, err := screen.InputRevision(assigned.Spec)
	if err != nil || revision != record.InputRevision {
		return hold, nil
	}
	selected := selectedDelivery{screen: assigned, fingerprint: eligible.Fingerprint, target: observed.target.Target, output: observed.target.Output, skip: eligible.Skip}
	if selected.skip {
		selected.setRevision, err = eligible.Revision()
		if err != nil {
			return hold, nil
		}
	}

	base, drawing := record.Overlay.Base, record.Overlay.Drawing
	if base.Unit.Namespace != d.Namespace {
		return hold, nil
	}
	drawing.SleepUntil = end.In(observed.sleep.location).Format("15:04")
	var image artifact.Metadata
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	err = imageprocessing.RuntimeAdmission.Do(ctx, func(ctx context.Context) error {
		return imageprocessing.Process(ctx, func(work context.Context) error {
			png, err := s.Repository.Read(work, base.ImageDigest)
			if err != nil {
				return err
			}
			if len(png) != base.Size {
				return artifact.ErrCorrupt
			}
			if err := observed.target.ValidateOutput(work, png); err != nil {
				return err
			}
			image, release, err = s.derivedImage(work, base, png, observed.target, drawing)
			return err
		})
	})
	if err != nil {
		observe.OverlayFallbacks.Inc()
		return hold, nil
	}
	// The same barrier as normal delivery rechecks live Screen settings,
	// assignment, target, identity and credentials after image processing.
	if err := s.validateIssuance(ctx, d, selected, token); err != nil {
		if errors.Is(err, errDisplayUnauthorized) {
			return hold, err
		}
		return hold, nil
	}
	if asleep, currentEnd := observed.sleep.at(s.now()); !asleep || !currentEnd.Equal(end) {
		return hold, nil
	}
	if err := s.Repository.Issue(ctx, string(d.UID), image.ImageDigest, time.Now().UTC()); err != nil {
		observe.OverlayFallbacks.Inc()
		return hold, nil
	}
	return DisplayResponse{ImageURL: s.deviceURL(d.Name) + "/images/" + image.ImageDigest + ".png", Filename: image.Filename}, nil
}
