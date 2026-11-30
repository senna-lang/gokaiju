package resultcache

import "testing"

func TestOnlyProvenGoSeriesUsesAdapter(t *testing.T) {
	for _, v := range []string{"go1.25", "go1.25.0", "go1.25.7", "go1.25.99"} {
		if !supportedGo(v) {
			t.Errorf("proven series rejected: %s", v)
		}
	}
	for _, v := range []string{"", "devel go1.25", "go1.24.9", "go1.26.0", "go1.250.0", "go1.25rc1", "go1.25.custom", "go1.25.7-custom"} {
		if supportedGo(v) {
			t.Errorf("unknown toolchain admitted: %s", v)
		}
	}
}

func TestUnprovableBuildFlagsBypass(t *testing.T) {
	for _, flags := range []string{"", "-tags=integration", "-count=1 -trimpath", "-mod=vendor", "-modfile=alternate.mod"} {
		if !provableFlags(flags) {
			t.Errorf("enumerable flags rejected: %q", flags)
		}
	}
	for _, flags := range []string{"-overlay=overlay.json", "-toolexec=wrapper", "-pkgdir=external", "-compiler=gccgo", "-ldflags=-extld=custom", "-asmflags=-Iexternal", "-tags='a b'"} {
		if provableFlags(flags) {
			t.Errorf("unproven build inputs admitted: %q", flags)
		}
	}
}

func TestFixedIdentityIncludesEveryExecutionPolicy(t *testing.T) {
	base := FixedIdentity(Digest("build"), Digest("binary"), Digest("implementation"), nil, 2, 10)
	for name, got := range map[string]string{
		"build":          FixedIdentity(Digest("new build"), Digest("binary"), Digest("implementation"), nil, 2, 10),
		"binary":         FixedIdentity(Digest("build"), Digest("new binary"), Digest("implementation"), nil, 2, 10),
		"implementation": FixedIdentity(Digest("build"), Digest("binary"), Digest("new implementation"), nil, 2, 10),
		"workers":        FixedIdentity(Digest("build"), Digest("binary"), Digest("implementation"), nil, 1, 10),
		"timeout":        FixedIdentity(Digest("build"), Digest("binary"), Digest("implementation"), nil, 2, 11),
	} {
		if got == base {
			t.Errorf("%s did not affect fingerprint", name)
		}
	}
}
