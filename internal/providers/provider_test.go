package providers

import (
	"strings"
	"testing"
)

func TestCredentialMissingNamesVariable(t *testing.T) {
	t.Setenv("FT_TEST_KEY", "")
	_, err := Credential("FT_TEST_KEY")
	if err == nil || !strings.Contains(err.Error(), "FT_TEST_KEY") {
		t.Fatalf("got %v", err)
	}
	t.Setenv("FT_TEST_KEY", " abc ")
	if v, err := Credential("FT_TEST_KEY"); err != nil || v != "abc" {
		t.Fatalf("got %q %v", v, err)
	}
}

func TestUnknownProvider(t *testing.T) {
	if _, err := New("nope"); err == nil || !strings.Contains(err.Error(), "unknown provider") {
		t.Fatalf("got %v", err)
	}
}

func TestHyperparametersSet(t *testing.T) {
	if got := (Hyperparameters{Epochs: 2, LoRARank: 8}).Set(); strings.Join(got, ",") != "epochs,lora_rank" {
		t.Fatalf("got %v", got)
	}
}
