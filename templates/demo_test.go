package templates

import "testing"

func TestDemo(t *testing.T) {
	om, err := Demo("order-management")
	if err != nil || len(om) != 1 || om[0].Name != "support.jsonl" || om[0].Conversations != 30 {
		t.Fatalf("order-management: %+v %v", om, err)
	}
	for _, name := range []string{"blank", "sales-extractor"} {
		if d, err := Demo(name); err != nil || len(d) != 0 {
			t.Errorf("%s: %+v %v", name, d, err)
		}
	}
	if _, err := Demo("nope"); err == nil {
		t.Error("an unknown template has demo data")
	}
}
