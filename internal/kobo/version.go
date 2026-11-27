package kobo

import (
	"regexp"
	"strconv"
)

const (
	ThrottledBeatScheduler = "kobo.apps.beat.schedulers:ThrottledDatabaseScheduler"
	DatabaseBeatScheduler  = "django_celery_beat.schedulers:DatabaseScheduler"
)

// KPI release tags look like 2.026.07g: major, year, week, optional letter.
var kpiRelease = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)([a-z]?)$`)

type kpiVersion struct {
	parts  [3]int
	letter string
}

var throttledSchedulerSince = kpiVersion{parts: [3]int{2, 26, 7}, letter: "g"}

func parseKPIVersion(tag string) (kpiVersion, bool) {
	m := kpiRelease.FindStringSubmatch(tag)
	if m == nil {
		return kpiVersion{}, false
	}
	var v kpiVersion
	for i := range 3 {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return kpiVersion{}, false
		}
		v.parts[i] = n
	}
	v.letter = m[4]
	return v, true
}

func (v kpiVersion) less(o kpiVersion) bool {
	for i := range 3 {
		if v.parts[i] != o.parts[i] {
			return v.parts[i] < o.parts[i]
		}
	}
	return v.letter < o.letter
}

// BeatScheduler treats a tag that is not a release (a branch build, "latest") as current.
func BeatScheduler(kpiTag string) string {
	v, ok := parseKPIVersion(kpiTag)
	if ok && v.less(throttledSchedulerSince) {
		return DatabaseBeatScheduler
	}
	return ThrottledBeatScheduler
}
