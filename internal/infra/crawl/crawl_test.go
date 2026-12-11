package crawl_test

import (
	"testing"

	"github.com/perryprojects/qdrant-prototype/internal/infra/crawl"
)

func TestMaskRemovesAddressesGreetedAndListedNames(t *testing.T) {
	t.Parallel()
	names := []string{"Jane Roe", " ", "Rex"}
	for in, want := range map[string]string{
		"Hi Anna, your order":                      "Hi [name], your order",
		"Write to jane.roe+news@example.co.uk now": "Write to [email] now",
		"This e-mail was sent to JANE ROE.":        "This e-mail was sent to [name].",
		"Billing AddressJane Roe0000 W":            "Billing Address[name]0000 W",
		"Rex Rexford":                              "[name] Rexford",
		"Rexona and Rex":                           "Rexona and [name]",
		"Hallo Max! Black Friday\x00":              "Hallo [name]! Black Friday",
		"50% off everything":                       "50% off everything",
	} {
		if got := crawl.Mask(names, in); got != want {
			t.Errorf("mask(%q) = %q, want %q", in, got, want)
		}
	}
	if crawl.Mask(nil, "Rex") != "Rex" {
		t.Error("without names only addresses and greetings are masked")
	}
}
