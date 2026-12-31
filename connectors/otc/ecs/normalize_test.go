package ecs

import (
	"errors"
	"testing"

	"pricing-catalog/pkg/catalog"
)

func TestParsePrice(t *testing.T) {
	cases := []struct {
		raw, want string
	}{
		{"0,051175 EUR", "0.051175"},        // German decimal comma
		{"2.540000 EUR", "2.540000"},        // English decimal point
		{"1.201,000000 EUR", "1201.000000"}, // German thousands
		{"1,434.000000 EUR", "1434.000000"}, // English thousands
		{"122,850000 EUR", "122.850000"},
		{"0.000000 EUR", "0.000000"},
	}
	for _, c := range cases {
		got, err := parsePrice(c.raw, "EUR")
		if err != nil || got != c.want {
			t.Errorf("parsePrice(%q) = %q, %v; want %q", c.raw, got, err, c.want)
		}
	}

	bad := []string{"", "1,5 EUR", "1.234 EUR", "1,234,567 EUR", "1.234.567,00 EUR", "1,234,000000 EUR", "abc EUR", "1,000000"}
	for _, raw := range bad {
		if _, err := parsePrice(raw, "EUR"); !errors.Is(err, errBadAmount) {
			t.Errorf("parsePrice(%q) err = %v, want errBadAmount", raw, err)
		}
	}

	if _, err := parsePrice("1,000000 CHF", "EUR"); !errors.Is(err, errCurrency) {
		t.Errorf("currency mismatch err = %v", err)
	}
}

func TestTermTotal(t *testing.T) {
	cases := []struct {
		amount string
		months int
		want   string
	}{
		{"19.541667", 24, "469.00"},
		{"21.500000", 12, "258.00"},
		{"1139.916667", 36, "41037.00"},
		{"15.242500", 24, "365.82"},
	}
	for _, c := range cases {
		got, err := termTotal(c.amount, c.months)
		if err != nil || got != c.want {
			t.Errorf("termTotal(%s, %d) = %q, %v; want %q", c.amount, c.months, got, err, c.want)
		}
	}
	if _, err := termTotal("19.541700", 24); err == nil {
		t.Error("want error when the total is not close to a whole cent")
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Open Linux":   "open_linux",
		"SUSE for SAP": "suse_for_sap",
		"RedHat Linux": "redhat_linux",
		"Windows":      "windows",
		" A--b ":       "a_b",
	} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func find(t *testing.T, records []catalog.PricingRecord, skuID, model string, dims map[string]string) catalog.PricingRecord {
	t.Helper()
	var hits []catalog.PricingRecord
	for _, r := range records {
		if r.ProviderSKUID != skuID || r.PurchaseModel != model {
			continue
		}
		match := true
		for k, v := range dims {
			if r.Dimensions[k] != v {
				match = false
			}
		}
		if match {
			hits = append(hits, r)
		}
	}
	if len(hits) != 1 {
		t.Fatalf("%s %s %v: %d matches, want 1", skuID, model, dims, len(hits))
	}
	return hits[0]
}

func TestOnDemandMapping(t *testing.T) {
	r := find(t, fixtureRecords(t), "OTC_S3M1_LI", "on_demand", nil)

	if r.Provider != "otc" || r.Product != "Elastic Cloud Server" || r.SKU != "OTC_S3M1_LI" {
		t.Fatalf("identity = %s/%s/%s", r.Provider, r.Product, r.SKU)
	}
	if r.ProviderProductID != "ELASTIC CLOUD SERVER (BUNDLED)" {
		t.Fatalf("provider product id = %q", r.ProviderProductID)
	}
	if r.Region != "eu-de" || r.BillingUnit != "hour" || r.PricingDimension != "instance_usage" {
		t.Fatalf("region/unit/dimension = %s/%s/%s", r.Region, r.BillingUnit, r.PricingDimension)
	}
	if r.Price != (catalog.Money{Amount: "0.051175", Currency: "EUR"}) {
		t.Fatalf("price = %+v", r.Price)
	}
	want := map[string]string{
		"flavor": "s3.medium.1", "flavor_family": "s3", "vcpus": "1",
		"memory_gib": "1", "operating_system": "open_linux",
	}
	if len(r.Dimensions) != len(want) {
		t.Fatalf("dimensions = %v", r.Dimensions)
	}
	for k, v := range want {
		if r.Dimensions[k] != v {
			t.Fatalf("dimension %s = %q, want %q", k, r.Dimensions[k], v)
		}
	}
	if r.Tier != nil {
		t.Fatal("flat rows must not carry a tier")
	}
	if r.Attributes["source_price"] != "0,051175 EUR" || r.Attributes["os_unit"] != "Open Linux" {
		t.Fatalf("attributes = %v", r.Attributes)
	}
}

func TestOperatingSystemsStayDistinct(t *testing.T) {
	records := fixtureRecords(t)
	want := map[string]string{
		"OTC_S3M1_LI": "0.051175", "OTC_S3M1_OR": "0.068514", "OTC_S3M1_SU": "0.100625",
		"OTC_S3M1_SA": "0.177675", "OTC_S3M1_RH": "0.081075", "OTC_S3M1_WI": "0.092981",
	}
	oses := map[string]bool{}
	for id, price := range want {
		r := find(t, records, id, "on_demand", nil)
		if r.Price.Amount != price {
			t.Errorf("%s price = %s, want %s", id, r.Price.Amount, price)
		}
		oses[r.Dimensions["operating_system"]] = true
	}
	if len(oses) != 6 {
		t.Fatalf("operating systems = %v, want 6 distinct", oses)
	}
}

func TestRegionsStayDistinct(t *testing.T) {
	records := fixtureRecords(t)
	de := find(t, records, "OTC_S3M1_LI", "on_demand", nil)
	nl := find(t, records, "OTC_S3M1_LI-eu-nl", "on_demand", nil)

	if de.SKU != nl.SKU {
		t.Fatalf("same flavor and OS should share a SKU: %q vs %q", de.SKU, nl.SKU)
	}
	if nl.Region != "eu-nl" || nl.Price.Amount != "0.039917" {
		t.Fatalf("eu-nl = %s %s", nl.Region, nl.Price.Amount)
	}
	if catalog.RecordKey(de) == catalog.RecordKey(nl) {
		t.Fatal("regions collide under RecordKey")
	}
}

func TestReservedPackages(t *testing.T) {
	records := fixtureRecords(t)

	monthly := find(t, records, "OTC_S3M1_LI", "reserved", map[string]string{"term_months": "12", "payment_option": "monthly"})
	if monthly.BillingUnit != "month" || monthly.PricingDimension != "reserved_package_monthly" || monthly.Price.Amount != "23.150000" {
		t.Fatalf("R12 = %s %s %s", monthly.BillingUnit, monthly.PricingDimension, monthly.Price.Amount)
	}
	if monthly.Attributes["price_basis"] != "monthly_fee" {
		t.Fatalf("R12 basis = %q", monthly.Attributes["price_basis"])
	}

	upfront := find(t, records, "OTC_S3M1_LI", "reserved", map[string]string{"term_months": "24", "payment_option": "upfront"})
	if upfront.PricingDimension != "reserved_package_upfront" || upfront.Price.Amount != "19.541667" {
		t.Fatalf("RU24 = %s %s", upfront.PricingDimension, upfront.Price.Amount)
	}
	if upfront.Attributes["derived_upfront_total"] != "469.00" {
		t.Fatalf("RU24 total = %q", upfront.Attributes["derived_upfront_total"])
	}

	// s3 has no 36-month package: the source sends zeros, which are skipped.
	for _, r := range records {
		if r.ProviderSKUID == "OTC_S3M1_LI" && r.Dimensions["term_months"] == "36" {
			t.Fatalf("emitted a 36-month package the source does not offer: %+v", r)
		}
	}

	// s9 has all six packages, including thousands separators.
	big := find(t, records, "OTC_S98XL4_WI", "reserved", map[string]string{"term_months": "36", "payment_option": "upfront"})
	if big.Price.Amount != "1139.916667" || big.Attributes["derived_upfront_total"] != "41037.00" {
		t.Fatalf("s9.8xlarge.4 RU36 = %s, total %s", big.Price.Amount, big.Attributes["derived_upfront_total"])
	}
	german := find(t, records, "OTC_S38XL1_WI", "reserved", map[string]string{"term_months": "12", "payment_option": "monthly"})
	if german.Price.Amount != "1201.000000" {
		t.Fatalf("s3.8xlarge.1 R12 = %s", german.Price.Amount)
	}
}

func TestStorageRowsExcluded(t *testing.T) {
	for _, r := range fixtureRecords(t) {
		if r.ProviderSKUID == "OTC_ECS_EL_BLST_SAS" {
			t.Fatal("EVS row under ECS should be out of scope")
		}
	}
}

func TestNoRecordKeyCollisions(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range fixtureRecords(t) {
		k := catalog.RecordKey(r)
		if seen[k] {
			t.Fatalf("duplicate key %s", k)
		}
		seen[k] = true
	}
}

func validItem() sourceItem {
	return sourceItem{
		ID: "X", IDGroup: "X", ProductID: "ECS", Flavor: "s3.medium.1", ProductName: "n",
		OSUnit: "Open Linux", Currency: "EUR", PriceAmount: "0,010000 EUR", Unit: "h",
		VCPU: "1", RAM: "1 GiB", ServiceType: "s3", ProductParameter: "ecs",
		ProductSection: "main", ProductFamily: "Compute", Region: "eu-de",
		FromOn: "1", UpTo: "999999999999",
		R12: "0,000000 EUR", R24: "0,000000 EUR", R36: "0,000000 EUR",
		RU12: "0,000000 EUR", RU24: "0,000000 EUR", RU36: "0,000000 EUR",
	}
}

func TestNormalizeRejectsUnexpectedRows(t *testing.T) {
	cases := map[string]struct {
		edit func(*sourceItem)
		want error
	}{
		"unit":      {func(s *sourceItem) { s.Unit = "GB" }, errUnexpectedUnit},
		"mrc":       {func(s *sourceItem) { s.IsMRC = true }, errMRC},
		"tiered":    {func(s *sourceItem) { s.IDGroupTiered = "G" }, errTiered},
		"tier span": {func(s *sourceItem) { s.UpTo = "100" }, errTiered},
		"empty":     {func(s *sourceItem) { s.Region = "" }, errEmptyField},
		"zero":      {func(s *sourceItem) { s.PriceAmount = "0,000000 EUR" }, errZeroUsage},
		"amount":    {func(s *sourceItem) { s.R12 = "n/a" }, errBadAmount},
		"currency":  {func(s *sourceItem) { s.Currency = "CHF" }, errCurrency},
	}
	for name, c := range cases {
		item := validItem()
		c.edit(&item)
		if _, err := normalize([]sourceItem{item}, "https://example.test/"); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}

	item := validItem()
	if _, err := normalize([]sourceItem{item, item}, "https://example.test/"); !errors.Is(err, errDuplicateRow) {
		t.Errorf("duplicate: err = %v", err)
	}
	if _, err := normalize(nil, "https://example.test/"); !errors.Is(err, errNoRecords) {
		t.Errorf("empty: err = %v", err)
	}
}

func TestNormalizeIsOrderIndependent(t *testing.T) {
	a, b := validItem(), validItem()
	b.ID, b.IDGroup, b.Region = "Y", "Y", "eu-nl"

	x, err := normalize([]sourceItem{a, b}, "https://example.test/")
	if err != nil {
		t.Fatal(err)
	}
	y, err := normalize([]sourceItem{b, a}, "https://example.test/")
	if err != nil {
		t.Fatal(err)
	}
	for i := range x {
		if catalog.RecordKey(x[i]) != catalog.RecordKey(y[i]) {
			t.Fatalf("order changed record %d", i)
		}
	}
}
