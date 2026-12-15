package testqueue

import (
	"reflect"
	"testing"
)

func TestActivitiesReportCurrentQueueResources(t *testing.T) {
	entries := []Entry{
		{Status: Running, Class: Heavy, fixture: sharedFixture, Request: Request{
			Owner: "shared", Argv: []string{"env", "TOKEN=example-secret", "/private/bin/make", "test-api", "/private/checkout"},
		}},
		{Status: Running, Class: Light, fixture: independent, Request: Request{Owner: "light"}},
		{Status: Queued, Class: Heavy, Request: Request{Owner: "broad", Argv: []string{"make", "test-db"}}},
		{Status: Queued, Class: Light, Request: Request{Owner: "focused"}},
		{Status: Done, Class: Heavy, fixture: sharedFixture, Request: Request{Owner: "finished"}},
	}
	want := map[string]Activity{
		"shared":  {Status: Running, Class: Heavy, Command: "make test-api"},
		"light":   {Status: Running, Class: Light, Command: "other"},
		"broad":   {Status: Queued, Class: Heavy, Command: "make test-db", Wait: "fixture-conflict", Holders: []string{"shared"}},
		"focused": {Status: Queued, Class: Light, Command: "other", Wait: "class-capacity", Holders: []string{"light"}},
	}
	if got := activities(entries, Limits{Heavy: 2, Light: 1}); !reflect.DeepEqual(got, want) {
		t.Fatalf("activities = %+v, want %+v", got, want)
	}

	got := activities(entries, Limits{Heavy: 1, Light: 2})
	if got["broad"].Wait != "class-capacity" || got["focused"].Wait != "awaiting-admission" || len(got["focused"].Holders) != 0 {
		t.Fatalf("activities after capacity change = %+v", got)
	}

	got = activities(entries, Limits{Heavy: 0, Light: 2})
	if got["broad"].Wait != "class-disabled" || len(got["broad"].Holders) != 0 {
		t.Fatalf("activity with no configured heavy slots = %+v", got["broad"])
	}
}
