package bd_test

import (
	"reflect"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
)

// movedCore answers one child under another parent than the edges read a moment before.
type movedCore struct{ bd.Core }

func (c movedCore) List(q bd.Query) ([]bd.Bead, error) {
	rows, err := c.Core.List(q)
	for i := range rows {
		if len(q.IDs) > 0 && rows[i].ID == "p2.1" {
			rows[i].Parent = "elsewhere"
		}
	}
	return rows, err
}

func TestChildrenOfEqualsListChildren(t *testing.T) {
	seed := []bd.Bead{
		{ID: "p1", Status: "open"}, {ID: "p2", Status: "open"}, {ID: "p3", Status: "open"},
		{ID: "p1.1", Parent: "p1", Status: "closed"}, {ID: "p1.2", Parent: "p1", Status: "open"},
		{ID: "p2.1", Parent: "p2", Status: "open"}, {ID: "p1.1.1", Parent: "p1.1", Status: "open"},
	}
	g := bdtest.New(t, seed...)
	defer bd.Use(g)()
	got, err := bd.ChildrenOf([]string{"p1", "p2", "p3"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p1", "p2", "p3"} {
		want, err := bd.ListChildren(id)
		if err != nil {
			t.Fatal(err)
		}
		kids, ok := got[id]
		if !ok || len(kids) != len(want) || len(want) > 0 && !reflect.DeepEqual(kids, want) {
			t.Errorf("ChildrenOf[%s] = %v (present %v), want %v", id, bd.IDs(kids), ok, bd.IDs(want))
		}
	}

	defer bd.Use(movedCore{g})()
	got, err = bd.ChildrenOf([]string{"p1", "p2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["p2"]; ok || len(got["p1"]) != 2 {
		t.Errorf("after a move got %v; want p2 absent, so its caller reads it alone, and p1 whole", got)
	}
}
