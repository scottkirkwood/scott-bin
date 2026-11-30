package dates

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Analysis holds date extraction and reliability assessment for a media file.
type Analysis struct {
	BestDate       time.Time
	DateSource     string // "exif_original", "exif_digitized", "exif_modify", "filename", "path", "none"
	Status         string // "ok", "missing", "epoch_reset", "gopro_possible_reset", "future_date", "exif_path_mismatch"
	FilenameDate   string
	PathDate       string
	IsGoPro        bool
	NormalizedStem string
}

var (
	reFilenameDateTime = regexp.MustCompile(`(?:^|[^0-9])(199[5-9]|20[0-2][0-9])[-_.]?(0[1-9]|1[0-2])[-_.]?(0[1-9]|[12][0-9]|3[01])(?:[-_T ]?([01][0-9]|2[0-3])[-_.]?([0-5][0-9])[-_.]?([0-5][0-9]))?(?:[^0-9]|$)`)
	rePathDate         = regexp.MustCompile(`(?:^|/)(19[6-9][0-9]|20[0-2][0-9])/(0[1-9]|1[0-2])(?:/(0[1-9]|[12][0-9]|3[01]))?(?:/|$)`)
	reGoProName        = regexp.MustCompile(`(?i)^(?:GOPR|GP|GH|GX)\d+`)
	reCopySuffix       = regexp.MustCompile(`(?i)(?:[\s_-]*(?:\(\d+\)|copy|crop|cropped|edit|edited|small|web|thumb|resized|v\d+))+$`)
)

// Analyze evaluates EXIF, filename, and path dates and flags anomalies.
func Analyze(relPath string, exifDate time.Time, exifSource, makeStr, modelStr string, now time.Time) Analysis {
	base := filepath.Base(relPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	var out Analysis
	out.NormalizedStem = normalizeStem(stem)

	camLower := strings.ToLower(makeStr + " " + modelStr)
	out.IsGoPro = strings.Contains(camLower, "gopro") || reGoProName.MatchString(stem)

	if fnDate, ok := parseFilenameDate(stem); ok {
		out.FilenameDate = fnDate.Format("2006-01-02")
	}
	if pDate, hasDay, ok := parsePathDate(filepath.ToSlash(relPath)); ok {
		if hasDay {
			out.PathDate = pDate.Format("2006-01-02")
		} else {
			out.PathDate = pDate.Format("2006-01")
		}
	}

	// Determine BestDate and Status.
	if !exifDate.IsZero() {
		out.BestDate = exifDate
		out.DateSource = exifSource
		out.Status = assessDateStatus(exifDate, out.PathDate, out.IsGoPro, now)
		return out
	}

	if fnDate, ok := parseFilenameDate(stem); ok {
		out.BestDate = fnDate
		out.DateSource = "filename"
		out.Status = assessDateStatus(fnDate, out.PathDate, out.IsGoPro, now)
		return out
	}

	if pDate, _, ok := parsePathDate(filepath.ToSlash(relPath)); ok {
		out.BestDate = pDate
		out.DateSource = "path"
		out.Status = assessDateStatus(pDate, out.PathDate, out.IsGoPro, now)
		return out
	}

	out.DateSource = "none"
	out.Status = "missing"
	return out
}

func assessDateStatus(d time.Time, pathDate string, isGoPro bool, now time.Time) string {
	y := d.Year()
	if y < 1995 {
		return "epoch_reset"
	}
	if y > now.Year()+1 {
		return "future_date"
	}
	if isGoPro && d.Month() == time.January && d.Day() <= 7 {
		switch y {
		case 2009, 2010, 2011, 2012, 2013, 2014, 2016:
			return "gopro_possible_reset"
		}
	}
	if len(pathDate) >= 4 {
		if py, err := strconv.Atoi(pathDate[:4]); err == nil {
			if py < 1995 {
				return "path_epoch_reset"
			}
			diff := y - py
			if diff < 0 {
				diff = -diff
			}
			if diff > 1 {
				return "exif_path_mismatch"
			}
		}
	}
	return "ok"
}

func parseFilenameDate(stem string) (time.Time, bool) {
	m := reFilenameDateTime.FindStringSubmatch(stem)
	if m == nil {
		return time.Time{}, false
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	hr, mn, sc := 0, 0, 0
	if m[4] != "" {
		hr, _ = strconv.Atoi(m[4])
		mn, _ = strconv.Atoi(m[5])
		sc, _ = strconv.Atoi(m[6])
	}
	t := time.Date(y, time.Month(mo), d, hr, mn, sc, 0, time.UTC)
	if t.Year() != y || int(t.Month()) != mo || t.Day() != d {
		return time.Time{}, false
	}
	return t, true
}

func parsePathDate(slashPath string) (time.Time, bool, bool) {
	m := rePathDate.FindStringSubmatch(slashPath)
	if m == nil {
		return time.Time{}, false, false
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d := 1
	hasDay := false
	if m[3] != "" {
		d, _ = strconv.Atoi(m[3])
		hasDay = true
	}
	t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
	return t, hasDay, true
}

func normalizeStem(stem string) string {
	s := strings.ToLower(strings.TrimSpace(stem))
	s = strings.TrimPrefix(s, "copy of ")
	s = reCopySuffix.ReplaceAllString(s, "")
	s = strings.Trim(s, " _-")
	return s
}
