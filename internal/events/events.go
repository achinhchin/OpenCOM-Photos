// Package events holds the fixed OpenCom CU 2026 schedule (12 Dec 2026,
// Engineering 100th Anniversary Building). Each event has one floor, so tagging the event sets the floor.
package events

import "time"

// Bangkok is the event's time zone. EXIF DateTimeOriginal has no zone, so
// capture times are parsed in this location.
var Bangkok = time.FixedZone("Asia/Bangkok", 7*60*60)

// Day is the event date (midnight, Bangkok).
var Day = time.Date(2026, 12, 12, 0, 0, 0, 0, Bangkok)

type Event struct {
	ID    string // stable key stored in the DB
	Name  string // display name
	Floor int    // 0 = any floor
	Start string // "HH:MM", empty = any time
	End   string
}

// All is the schedule in display order. IDs never change once photos use them.
var All = []Event{
	{"registration", "Registration", 1, "09:00", "16:00"},
	{"showcase", "Showcase", 1, "09:00", "16:00"},
	{"qa", "Q&A", 4, "09:00", "16:00"},
	{"stage1", "Stage #1", 2, "10:00", "11:30"},
	{"stage2", "Stage #2", 2, "13:00", "14:30"},
	{"stage3", "Stage #3", 2, "15:00", "16:30"},
	{"workshop1", "Workshop #1", 5, "10:00", "11:00"},
	{"workshop2", "Workshop #2", 5, "11:00", "12:00"},
	{"workshop3", "Workshop #3", 5, "13:00", "14:00"},
	{"workshop4", "Workshop #4", 5, "14:00", "15:00"},
	{"other", "Other", 0, "", ""},
}

// Floors that have events, in display order.
var Floors = []int{1, 2, 4, 5}

// ByID returns the event with that ID.
func ByID(id string) (Event, bool) {
	for _, e := range All {
		if e.ID == id {
			return e, true
		}
	}
	return Event{}, false
}

// ValidFloor reports whether f is a floor with events.
func ValidFloor(f int) bool {
	for _, x := range Floors {
		if x == f {
			return true
		}
	}
	return false
}

func clock(hhmm string) time.Time {
	t, _ := time.ParseInLocation("15:04", hhmm, Bangkok)
	return Day.Add(time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute)
}

// StartTime and EndTime return the event's slot on the event day.
// ok is false for events without a fixed time.
func (e Event) StartTime() (time.Time, bool) {
	if e.Start == "" {
		return time.Time{}, false
	}
	return clock(e.Start), true
}

func (e Event) EndTime() (time.Time, bool) {
	if e.End == "" {
		return time.Time{}, false
	}
	return clock(e.End), true
}

// Suggest returns the events whose slot contains t on the given floor
// (floor 0 = any floor). Used by admin tagging to pre-fill the event.
func Suggest(t time.Time, floor int) []Event {
	var out []Event
	for _, e := range All {
		s, ok1 := e.StartTime()
		en, ok2 := e.EndTime()
		if !ok1 || !ok2 {
			continue
		}
		if floor != 0 && e.Floor != floor {
			continue
		}
		if !t.Before(s) && t.Before(en) {
			out = append(out, e)
		}
	}
	return out
}
