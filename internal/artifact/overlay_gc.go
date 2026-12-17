package artifact

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/dayflower/arprt/internal/observe"
)

func (s *PVC) validateOverlayRetention(ctx context.Context) (err error) {
	var stage string
	defer func() { err = observe.AtMaintenanceStage(stage, err) }()
	for _, dir := range []string{"corners", "derived"} {
		stage = "validate-" + dir
		entries, err := os.ReadDir(filepath.Join(s.root, dir))
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if filepath.Ext(e.Name()) != ".json" {
				continue
			}
			p := filepath.Join(s.root, dir, e.Name())
			if dir == "derived" {
				// Check readability before collection. Decodable but invalid cache
				// entries are removed by collectOverlays.
				var r derivedRecord
				if err := readJSON(p, &r); err != nil {
					return err
				}
				continue
			}
			var disk CornerRecord
			if err := strictRead(p, MaxDeviceRecordBytes, &disk); err != nil {
				return err
			}
			if !validCorner(disk, disk.DeviceUID) {
				return ErrCorrupt
			}
			r, err := s.corner(disk.DeviceUID)
			if err != nil {
				return err
			}
			if digest([]byte(r.DeviceUID))+".json" != e.Name() {
				return ErrCorrupt
			}
			if r.Pending != nil && r.Pending.TransactionID != "" {
				return ErrPending
			}
		}
	}
	return nil
}

// Collect cache references by their own use time, independently of base latest
// and shared digest issuance. Otherwise equal bytes from successive successes
// would retain an unbounded number of old provenance/cache records.
func (s *PVC) collectOverlays(ctx context.Context, retained map[string]bool, uids map[string]bool, now time.Time) error {
	for imageDigest := range s.pins {
		retained[imageDigest] = true
	}
	pending := map[string]bool{}
	entries, err := os.ReadDir(filepath.Join(s.root, "corners"))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if filepath.Ext(e.Name()) != ".json" {
			continue
		}
		p := filepath.Join(s.root, "corners", e.Name())
		var r CornerRecord
		if err := readJSON(p, &r); err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		// A snapshot older than a new device record must not collect that record.
		if !uids[r.DeviceUID] && now.Sub(info.ModTime()) >= 24*time.Hour {
			if err := os.Remove(p); err != nil {
				return err
			}
			continue
		}
		for _, pair := range r.Pairs {
			for _, ref := range []string{pair.StateRef, pair.CandidateRef} {
				if ref == "" {
					continue
				}
				m, err := s.manifest(ref)
				if err != nil {
					return err
				}
				retained[m.Metadata.ImageDigest] = true
			}
		}
		if r.Pending != nil {
			pending[r.Pending.Proposed.ImageDigest] = true
			retained[r.Pending.Proposed.ImageDigest] = true
			if r.Pending.Previous != nil {
				pending[r.Pending.Previous.ImageDigest] = true
				retained[r.Pending.Previous.ImageDigest] = true
			}
		}
	}
	if err := syncDir(filepath.Join(s.root, "corners")); err != nil {
		return err
	}
	entries, err = os.ReadDir(filepath.Join(s.root, "derived"))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if filepath.Ext(e.Name()) != ".json" {
			continue
		}
		p := filepath.Join(s.root, "derived", e.Name())
		var r derivedRecord
		if err := readJSON(p, &r); err != nil {
			return err
		}
		if validDerived(r, e.Name()[:len(e.Name())-5]) &&
			(now.Sub(r.LastUsedAt) < 24*time.Hour+time.Minute || pending[r.Output.ImageDigest] || s.pins[r.Output.ImageDigest] > 0) {
			retained[r.Output.ImageDigest] = true
		} else if err := os.Remove(p); err != nil {
			return err
		}
	}
	return nil
}
