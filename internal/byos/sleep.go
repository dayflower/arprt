package byos

import (
	"math"
	"time"

	api "github.com/dayflower/arprt/api/v1alpha1"
)

type sleepSchedule struct {
	location *time.Location
	start    time.Duration
	end      time.Duration
}

func newSleepSchedule(spec *api.DeviceSleep) sleepSchedule {
	if spec == nil {
		return sleepSchedule{}
	}
	if !explicitTimeZone(spec.TimeZone) {
		return sleepSchedule{}
	}
	location, err := time.LoadLocation(spec.TimeZone)
	if err != nil {
		return sleepSchedule{}
	}
	start, startErr := time.Parse("15:04", spec.Start)
	end, endErr := time.Parse("15:04", spec.End)
	if startErr != nil || endErr != nil || start.Format("15:04") != spec.Start || end.Format("15:04") != spec.End || start.Equal(end) {
		return sleepSchedule{}
	}
	s := sleepSchedule{location: location, start: time.Duration(start.Hour()*60+start.Minute()) * time.Minute,
		end: time.Duration(end.Hour()*60+end.Minute()) * time.Minute}
	if s.end < s.start {
		s.end += 24 * time.Hour
	}
	return s
}

// at returns an active sleep end or the next sleep start. A zero boundary
// indicates normal polling without a valid schedule.
func (s sleepSchedule) at(now time.Time) (asleep bool, boundary time.Time) {
	if s.location == nil {
		return false, time.Time{}
	}
	year, month, day := now.In(s.location).Date()
	// Use UTC only as a coordinate for civil dates. The surrounding dates
	// cover overnight windows and time-zone changes that skip a whole date.
	today := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	var start, end time.Time
	for offset := -3; offset <= 3; offset++ {
		date := today.AddDate(0, 0, offset)
		from := wallBoundary(date.Add(s.start), s.location, false)
		until := wallBoundary(date.Add(s.end), s.location, true)
		if !from.Before(until) {
			continue
		}
		if !end.IsZero() && !from.After(end) {
			if until.After(end) {
				end = until
			}
			continue
		}
		if now.Before(end) {
			if now.Before(start) {
				return false, start
			}
			return true, end
		}
		start, end = from, until
	}
	if now.Before(start) {
		return false, start
	}
	return now.Before(end), end
}

// wallBoundary maps civil time to an instant. Look at the constant-offset
// segments around the requested time so gaps and repeated times can be
// resolved explicitly, including changes by fractions of an hour or a day.
func wallBoundary(wall time.Time, location *time.Location, latest bool) time.Time {
	const search = 48 * time.Hour
	limit := wall.Add(search)
	var match, gapTime, gapWall time.Time
	for cursor := wall.Add(-search); cursor.Before(limit); {
		local := cursor.In(location)
		_, offset := local.Zone()
		_, end := local.ZoneBounds()
		switch {
		case end.IsZero() || end.After(limit):
			end = limit
		case !end.After(cursor):
			// The extrapolated POSIX zone bounds can use day 365 as the
			// end of a leap year. Continue segment lookup on January 1.
			end = time.Date(cursor.Year()+1, time.January, 1, 0, 0, 0, 0, time.UTC)
			if end.After(limit) {
				end = limit
			}
		}
		shift := time.Duration(offset) * time.Second
		candidate := wall.Add(-shift)
		if !candidate.Before(cursor) && candidate.Before(end) {
			if !latest {
				return candidate
			}
			match = candidate
		}
		if nextWall := cursor.Add(shift); nextWall.After(wall) && (gapWall.IsZero() || nextWall.Before(gapWall)) {
			gapWall, gapTime = nextWall, cursor
		}
		cursor = end.UTC()
	}
	if !match.IsZero() {
		return match
	}
	return gapTime
}

// pollSeconds rounds up because the device starts its timer after receiving
// the response. Use the BYOS interval bounds even for a long repeated day.
func pollSeconds(now, boundary time.Time) int {
	return int(min(86400, max(1, math.Ceil(boundary.Sub(now).Seconds()))))
}
