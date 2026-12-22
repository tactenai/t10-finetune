package reviewapp

import (
	"fmt"
	"testing"
)

func TestAssignee(t *testing.T) {
	two := []string{"usr_a", "usr_b"}
	three := append([]string{"usr_c"}, two...)
	counts := map[string]int{}
	moved := 0
	for i := range 3000 {
		id := fmt.Sprintf("rec_%d", i)
		a := Assignee(id, two)
		if a != Assignee(id, []string{"usr_b", "usr_a"}) {
			t.Fatal("the order of the reviewer list changes the share")
		}
		b := Assignee(id, three)
		counts[b]++
		if a != b {
			moved++
			if b != "usr_c" {
				t.Fatalf("%s moved from %s to %s, not to the reviewer added", id, a, b)
			}
		}
	}
	for _, r := range three {
		if counts[r] < 800 || counts[r] > 1200 {
			t.Errorf("%s has %d of 3000", r, counts[r])
		}
	}
	if moved < 800 || moved > 1200 {
		t.Errorf("%d moved to the new reviewer, want about a third", moved)
	}
	if Assignee("x", nil) != "" {
		t.Error("no reviewers, yet an assignee")
	}
}
