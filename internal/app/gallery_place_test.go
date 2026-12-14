package app

import (
	"encoding/json"
	"testing"

	"github.com/achinhchin/OpenCOM-Photos/internal/events"
)

// The filter tree: leaves (events and per-floor remainders) are ORed.
func TestAPIPhotosPlaces(t *testing.T) {
	photos := []gPhoto{
		{gid("qa"), "09:30", "registration", 1, 0, ""},
		{gid("qb"), "10:15", "workshop1", 5, 0, ""},
		{gid("qc"), "11:15", "workshop2", 5, 0, ""},
		{gid("qd"), "10:30", "stage1", 2, 0, ""},
		{gid("qe"), "12:00", "", 5, 0, ""},      // floor 5, no event yet
		{gid("qf"), "12:10", "other", 5, 0, ""}, // floor 5, "Other"
		{gid("qg"), "", "", 0, 0, ""},           // not tagged at all
		{gid("qh"), "12:20", "other", 0, 0, ""}, // "Other", no floor
	}
	_, h := galleryServer(t, photos)
	cases := map[string]string{
		// All of Floor 5 (its events + its remainder) OR Stage #1.
		"?place=workshop1&place=workshop2&place=workshop3&place=workshop4&place=rest:5&place=stage1": "qb,qd,qc,qe,qf",
		"?place=rest:5":                    "qe,qf",
		"?place=rest:0":                    "qg",
		"?place=registration&place=rest:0": "qa,qg",
		"?place=other":                     "qf,qh",
		"?place=workshop1&from=11:00":      "",
	}
	for q, want := range cases {
		if got := ids(getPage(t, h, "/api/photos"+q)); got != want {
			t.Errorf("%s: got %q want %q", q, got, want)
		}
	}
	for _, bad := range []string{"?place=rest:3", "?place=rest:x", "?place=nope", "?place=rest:05"} {
		if w := get(t, h, "/api/photos"+bad); w.Code != 400 {
			t.Errorf("%s: status %d, want 400", bad, w.Code)
		}
	}
	var f facets
	if err := json.Unmarshal(get(t, h, "/api/facets").Body.Bytes(), &f); err != nil {
		t.Fatal(err)
	}
	rest := map[int]int{}
	for _, r := range f.Rest {
		rest[r.Floor] = r.Count
	}
	if rest[5] != 2 || rest[0] != 1 || rest[1] != 0 {
		t.Errorf("rest counts %v", rest)
	}
	if len(f.Minutes) != histEnd-histStart || f.Minutes[90] != 1 || f.Start != "08:00" { // 09:30 = minute 90
		t.Errorf("minutes len %d [90]=%d start %s", len(f.Minutes), f.Minutes[90], f.Start)
	}
}

// The face filter sends every match as id=: the caps must line up.
func TestFindIDsFitPhotoQuery(t *testing.T) {
	if findLimit > pageMax {
		t.Fatalf("findLimit %d > pageMax %d: /api/photos would reject a full face result", findLimit, pageMax)
	}
	// Every tree leaf ticked at once must fit maxMulti.
	n := 1 + 1 // "other" + rest:0
	for _, fl := range events.Floors {
		n += len(floorEvents(fl)) + 1
	}
	if n > maxMulti {
		t.Fatalf("%d tree leaves > maxMulti %d", n, maxMulti)
	}
}
