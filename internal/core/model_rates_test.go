package core

import "testing"

func TestParseCatalogRate(t *testing.T) {
	for _, raw := range []string{"0", "0.00X", "0×", "X0.000 credits", ".0", "+0e+9", "0.0E-999"} {
		if rate, zero := ParseCatalogRate(raw); !zero || rate != "0" {
			t.Errorf("明确零倍率 %q 被拒绝：%q", raw, rate)
		}
	}
	for _, raw := range []string{"0.25", "1e-999x", "5×", "x 1.0 credits"} {
		if rate, zero := ParseCatalogRate(raw); zero || rate == "" {
			t.Errorf("正倍率 %q 误分类：%q", raw, rate)
		}
	}
	for _, raw := range []string{"", "低", "高", "免费", "free", "null", "0x0", "0xx", "0×x", "-1", "NaN", "0.0_0", "Inf", "0 / 1"} {
		if rate, zero := ParseCatalogRate(raw); zero || rate != "" {
			t.Errorf("未知倍率 %q 误分类：%q", raw, rate)
		}
	}
}
