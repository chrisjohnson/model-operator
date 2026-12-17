package workload

import "testing"

func TestParseProgress(t *testing.T) {
	log := `ok       small.bin
fetch    big.rad (1048576 of 42733756416 bytes present) from o/r@abc
         120 of 40750 MiB
         240 of 40750 MiB
`
	p, ok := ParseProgress(log)
	if !ok || p.Path != "big.rad" || p.BytesDownloaded != 240<<20 || p.BytesTotal != 40750<<20 {
		t.Errorf("%+v %v", p, ok)
	}
	// finished
	if _, ok := ParseProgress(log + "verify   big.rad\nok       big.rad (downloaded)\n"); ok {
		t.Error("a finished file is not in progress")
	}
	// a resume reports what is already there before the first minute passes
	if p, ok := ParseProgress("fetch    big.rad (5000000 of 42733756416 bytes present) from o/r@abc\n"); !ok || p.BytesDownloaded != 5000000 {
		t.Errorf("%+v %v", p, ok)
	}
	if _, ok := ParseProgress("ok       a\nok       b\n"); ok {
		t.Error("nothing downloading")
	}
}
