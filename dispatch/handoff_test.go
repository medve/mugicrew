package dispatch

import (
	"errors"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
)

func TestHandoffWaitsForPublish(t *testing.T) {
	for _, mode := range []string{"published", "batch failed", "late hold"} {
		t.Run(mode, func(t *testing.T) {
			b := bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "in_progress"}
			f := bdtest.New(t, b)
			e := &effort{}
			ctx := publishCtx{id: b.ID, in: &e.intent}
			if err := bd.CloseWithHandoffOnPublish(ctx, b.ID, bd.BuiltReason, bd.Handoff{Head: "verified"}); err != nil {
				t.Fatal(err)
			}
			if c, _ := f.Comments(b.ID); len(c) != 0 {
				t.Fatal("premature comment")
			}
			if mode == "batch failed" {
				f.FailOn("Batch", "*", errors.New("write refused"))
			}
			if mode == "late hold" {
				e.intent.Close = nil
			}
			err := e.publish(b)
			if (err != nil) != (mode == "batch failed") {
				t.Fatal(err)
			}
			c, _ := f.Comments(b.ID)
			if mode == "published" {
				if len(c) != 1 || !strings.Contains(c[0].Text, "verified") {
					t.Fatalf("comments %+v", c)
				}
			} else if len(c) != 0 {
				t.Fatal("published on hold or failure")
			}
		})
	}
}
