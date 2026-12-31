package ecs

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"pricing-catalog/pkg/catalog"
)

const (
	providerName = "otc"
	productName  = "Elastic Cloud Server"
	sourceType   = "otc_price_calculator_api"

	sectionMain   = "main"
	familyCompute = "Compute"
	unitHour      = "h"

	purchaseOnDemand = "on_demand"
	purchaseReserved = "reserved"

	billingHour  = "hour"
	billingMonth = "month"

	dimensionUsage           = "instance_usage"
	dimensionReservedMonthly = "reserved_package_monthly"
	dimensionReservedUpfront = "reserved_package_upfront"

	paymentMonthly = "monthly"
	paymentUpfront = "upfront"

	// flatFrom and flatTo are the bounds every untiered row carries.
	flatFrom = "1"
	flatTo   = "999999999999"
)

var (
	errEmptyField     = errors.New("required field is empty")
	errUnexpectedUnit = errors.New("unexpected billing unit")
	errTiered         = errors.New("tiered rows are not supported")
	errMRC            = errors.New("monthly recurring charge rows are not supported")
	errBadAmount      = errors.New("unrecognised price format")
	errCurrency       = errors.New("price currency does not match the row currency")
	errZeroUsage      = errors.New("pay-per-use price is zero")
	errNoRecords      = errors.New("no in-scope rows")
	errDuplicateRow   = errors.New("duplicate row id")
)

// amountPattern matches the API's price strings. The API mixes two
// locales: "0,051175 EUR" and "1.201,000000 EUR" (German) next to
// "2.540000 EUR" and "1,434.000000 EUR" (English). Every value carries
// exactly six decimals, which is what makes the two locales tell apart.
var amountPattern = regexp.MustCompile(`^([0-9]{1,3}(?:([.,])[0-9]{3})*|[0-9]+)([.,])([0-9]{6}) ([A-Z]{3})$`)

var memoryPattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) GiB$`)

// reservedOption is one reserved package column of a row.
type reservedOption struct {
	months    int
	payment   string
	dimension string
	value     func(sourceItem) string
}

// reservedOptions lists the six reserved columns in a fixed order. R* is
// the monthly fee of a package paid monthly; RU* is the price of a package
// paid up front, published as a monthly amount (see DESIGN.md).
var reservedOptions = []reservedOption{
	{12, paymentMonthly, dimensionReservedMonthly, func(s sourceItem) string { return s.R12 }},
	{24, paymentMonthly, dimensionReservedMonthly, func(s sourceItem) string { return s.R24 }},
	{36, paymentMonthly, dimensionReservedMonthly, func(s sourceItem) string { return s.R36 }},
	{12, paymentUpfront, dimensionReservedUpfront, func(s sourceItem) string { return s.RU12 }},
	{24, paymentUpfront, dimensionReservedUpfront, func(s sourceItem) string { return s.RU24 }},
	{36, paymentUpfront, dimensionReservedUpfront, func(s sourceItem) string { return s.RU36 }},
}

// normalize turns API rows into canonical records. Rows outside the ECS
// compute scope (the EVS disk prices the API lists under ECS) are skipped;
// any in-scope row the connector cannot read exactly is an error.
func normalize(items []sourceItem, sourceURL string) ([]catalog.PricingRecord, error) {
	seen := make(map[string]struct{}, len(items))
	var records []catalog.PricingRecord

	for _, item := range items {
		if !inScope(item) {
			continue
		}
		if _, dup := seen[item.ID]; dup {
			return nil, fmt.Errorf("row %s: %w", item.ID, errDuplicateRow)
		}
		seen[item.ID] = struct{}{}

		rowRecords, err := normalizeItem(item, sourceURL)
		if err != nil {
			return nil, fmt.Errorf("row %s: %w", item.ID, err)
		}
		records = append(records, rowRecords...)
	}

	if len(records) == 0 {
		return nil, errNoRecords
	}

	sort.Slice(records, func(i, j int) bool {
		return catalog.RecordKey(records[i]) < catalog.RecordKey(records[j])
	})
	return records, nil
}

func inScope(item sourceItem) bool {
	return item.ProductSection == sectionMain && item.ProductFamily == familyCompute
}

func normalizeItem(item sourceItem, sourceURL string) ([]catalog.PricingRecord, error) {
	required := map[string]string{
		"id":           item.ID,
		"opiFlavour":   item.Flavor,
		"osUnit":       item.OSUnit,
		"region":       item.Region,
		"currency":     item.Currency,
		"priceAmount":  item.PriceAmount,
		"productId":    item.ProductID,
		"serviceType":  item.ServiceType,
		"vCpu":         item.VCPU,
		"ram":          item.RAM,
		"_idGroup":     item.IDGroup,
		"productName":  item.ProductName,
		"productIdPar": item.ProductParameter,
	}
	for _, name := range sortedKeys(required) {
		if strings.TrimSpace(required[name]) == "" {
			return nil, fmt.Errorf("%s: %w", name, errEmptyField)
		}
	}

	if item.Unit != unitHour {
		return nil, fmt.Errorf("%w %q", errUnexpectedUnit, item.Unit)
	}
	if item.IsMRC {
		return nil, errMRC
	}
	if item.IDGroupTiered != "" || item.FromOn.String() != flatFrom || item.UpTo.String() != flatTo {
		return nil, fmt.Errorf("%w (group %q, %s to %s)", errTiered, item.IDGroupTiered, item.FromOn, item.UpTo)
	}

	memory, err := parseMemory(item.RAM)
	if err != nil {
		return nil, err
	}
	if _, err := strconv.Atoi(item.VCPU); err != nil {
		return nil, fmt.Errorf("vCpu %q: %w", item.VCPU, err)
	}

	hourly, err := parsePrice(item.PriceAmount, item.Currency)
	if err != nil {
		return nil, fmt.Errorf("priceAmount: %w", err)
	}
	if isZero(hourly) {
		return nil, errZeroUsage
	}

	base := func() map[string]string {
		return map[string]string{
			"flavor":           item.Flavor,
			"flavor_family":    item.ServiceType,
			"vcpus":            item.VCPU,
			"memory_gib":       memory,
			"operating_system": slug(item.OSUnit),
		}
	}

	records := []catalog.PricingRecord{
		newRecord(item, sourceURL, purchaseOnDemand, billingHour, dimensionUsage, base(), hourly, item.PriceAmount, nil),
	}

	for _, opt := range reservedOptions {
		raw := opt.value(item)
		amount, err := parsePrice(raw, item.Currency)
		if err != nil {
			return nil, fmt.Errorf("reserved %d months %s: %w", opt.months, opt.payment, err)
		}
		// A zero means the package is not offered for this flavor (most
		// families have no 36-month term). It is not a free package.
		if isZero(amount) {
			continue
		}

		dims := base()
		dims["term_months"] = strconv.Itoa(opt.months)
		dims["payment_option"] = opt.payment

		extra := map[string]string{}
		if opt.payment == paymentUpfront {
			total, err := termTotal(amount, opt.months)
			if err != nil {
				return nil, fmt.Errorf("reserved %d months upfront: %w", opt.months, err)
			}
			extra["price_basis"] = "monthly_equivalent_of_upfront_payment"
			extra["derived_upfront_total"] = total
		} else {
			extra["price_basis"] = "monthly_fee"
		}

		records = append(records, newRecord(item, sourceURL, purchaseReserved, billingMonth, opt.dimension, dims, amount, raw, extra))
	}

	return records, nil
}

func newRecord(
	item sourceItem,
	sourceURL, purchaseModel, billingUnit, dimension string,
	dims map[string]string,
	amount, rawPrice string,
	extra map[string]string,
) catalog.PricingRecord {
	attrs := map[string]string{
		"product_name":      item.ProductName,
		"product_category":  item.ProductCategory,
		"os_unit":           item.OSUnit,
		"source_unit":       item.Unit,
		"source_price":      rawPrice,
		"id_group":          item.IDGroup,
		"service_parameter": item.ProductParameter,
	}
	if item.Description != "" {
		attrs["description"] = item.Description
	}
	if item.AdditionalText != "" {
		attrs["additional_text"] = item.AdditionalText
	}
	for k, v := range extra {
		attrs[k] = v
	}

	return catalog.PricingRecord{
		Provider:          providerName,
		Product:           productName,
		SKU:               item.IDGroup,
		ProviderProductID: item.ProductID,
		ProviderSKUID:     item.ID,
		Region:            item.Region,
		PurchaseModel:     purchaseModel,
		BillingUnit:       billingUnit,
		PricingDimension:  dimension,
		Dimensions:        dims,
		Price:             catalog.Money{Amount: amount, Currency: item.Currency},
		Source:            catalog.Source{Type: sourceType, URL: sourceURL},
		Attributes:        attrs,
	}
}

// parsePrice converts an API price string to a canonical decimal string
// without going through floating point, and checks its currency.
func parsePrice(raw, currency string) (string, error) {
	m := amountPattern.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", fmt.Errorf("%w: %q", errBadAmount, raw)
	}
	intPart, groupSep, decSep, frac, cur := m[1], m[2], m[3], m[4], m[5]
	if groupSep != "" && groupSep == decSep {
		return "", fmt.Errorf("%w: %q", errBadAmount, raw)
	}
	if cur != currency {
		return "", fmt.Errorf("%w: %q vs %q", errCurrency, cur, currency)
	}

	digits := strings.TrimLeft(strings.NewReplacer(".", "", ",", "").Replace(intPart), "0")
	if digits == "" {
		digits = "0"
	}
	return digits + "." + frac, nil
}

func isZero(amount string) bool {
	return strings.Trim(amount, "0.") == ""
}

// termTotal multiplies the published monthly-equivalent upfront amount by
// the term and rounds to cents. The source prints six decimals, so the
// product can be off by a few millionths (19.541667 x 24 = 469.000008).
// A product more than half a tenth of a cent from a whole cent means the
// "monthly equivalent" reading is wrong, so it is an error.
func termTotal(amount string, months int) (string, error) {
	r, ok := new(big.Rat).SetString(amount)
	if !ok {
		return "", fmt.Errorf("%w: %q", errBadAmount, amount)
	}
	r.Mul(r, big.NewRat(int64(months), 1))

	cents := new(big.Rat).Mul(r, big.NewRat(100, 1))
	rounded := new(big.Rat).SetFrac(roundHalfUp(cents), big.NewInt(1))
	diff := new(big.Rat).Sub(cents, rounded)
	if diff.Abs(diff).Cmp(big.NewRat(1, 20)) > 0 {
		return "", fmt.Errorf("upfront total %s is not a whole number of cents", r.FloatString(6))
	}
	return new(big.Rat).Quo(rounded, big.NewRat(100, 1)).FloatString(2), nil
}

func roundHalfUp(r *big.Rat) *big.Int {
	half := new(big.Rat).Add(r, big.NewRat(1, 2))
	q := new(big.Int).Quo(half.Num(), half.Denom())
	return q
}

func parseMemory(raw string) (string, error) {
	m := memoryPattern.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", fmt.Errorf("ram %q: unrecognised format", raw)
	}
	return m[1], nil
}

// slug lowercases a source label and joins its words with underscores, so
// "SUSE for SAP" becomes "suse_for_sap". Unknown labels still map
// deterministically instead of being dropped.
func slug(s string) string {
	var b strings.Builder
	underscore := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			underscore = false
			continue
		}
		if !underscore && b.Len() > 0 {
			b.WriteByte('_')
			underscore = true
		}
	}
	return strings.TrimSuffix(b.String(), "_")
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
