package luffy

import (
	"errors"
	"testing"

	"jayulabs.org/mugicrew/bd"
)

// An Approval whose pin the container branch has moved past is retired before any session
// starts; an unreadable head, a matching head or a paused Approval is left to run as before.
func TestRunApprovalRetiresAnApprovalPastItsPin(t *testing.T) {
	boom := errors.New("branch unreadable")
	for _, tc := range []struct {
		name   string
		head   func(bd.Bead) (string, error)
		pause  bool
		retire bool
	}{
		{"moved head", func(bd.Bead) (string, error) { return "newtip", nil }, false, true},
		{"head at the pin", func(bd.Bead) (string, error) { return afkPin, nil }, false, false},
		{"unreadable head", func(bd.Bead) (string, error) { return "", boom }, false, false},
		{"empty head", func(bd.Bead) (string, error) { return "", nil }, false, false},
		{"paused approval", func(bd.Bead) (string, error) { return "newtip", nil }, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &afkRun{body: afkPacket(afkPin, afkLine), out: "Approved: x"}
			stubAFK(t, r)
			swap(t, &ApprovalMR.Head, tc.head)
			if tc.pause {
				r.f.Mutate("ws-appr", func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:manual") })
			}
			if err := runAFK(r); tc.retire && err != nil {
				t.Fatal(err)
			}
			a := r.f.Bead("ws-appr")
			retired := a.Status == "closed" && a.CloseReason == bd.ApprovalObsoletedReason
			if retired != tc.retire {
				t.Errorf("status %q reason %q, want retired=%v", a.Status, a.CloseReason, tc.retire)
			}
			if tc.retire && len(r.runs) != 0 {
				t.Errorf("%d sessions started, want none", len(r.runs))
			}
			if !tc.retire && len(r.runs) == 0 {
				t.Error("no session ran for an Approval that should run")
			}
		})
	}
}
