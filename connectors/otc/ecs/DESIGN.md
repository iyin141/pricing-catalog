# Open Telekom Cloud Elastic Cloud Server connector

Connector name: `otc-ecs`. Package: `connectors/otc/ecs`.

The connector turns the public list prices of Open Telekom Cloud (now sold
as T Cloud Public) Elastic Cloud Server virtual machines into
`catalog.PricingRecord` values. It covers pay-per-use and reserved package
prices for every flavor and operating system the source lists, in every
region the source lists.

## Sources

| Source | Used for |
|---|---|
| Open Telekom Cloud Price Calculator API: `https://calculator.otc-service.com/en/open-telekom-price-api/?serviceName=ecs` | All prices. Public JSON, no credentials. |
| Price Calculator API reference: `https://docs.otc.t-systems.com/price-calculator/api-ref` | Request parameters (`serviceName`, `region`, `limitFrom`, `limitMax`), the 500-record page limit, the response layout. |
| Pricing models page: `https://www.t-cloud-public.com/en/prices/pricing-models/computing-container` | How pay-per-use is metered and how reserved packages are paid. |

The API reference lists the response columns but does not define the
reserved columns (`R12` to `RU36`), `isMRC` or the `h` unit. Their meaning
below comes from the API's own column labels (`"R12": "Reserved (12
months)"`, `"RU12": "Reserved upfront (12 months)"`), the pricing models
page, and checks against the full live data set (690 rows, read on
31 Dec 2026, `cachedAt` 2026-11-13 22:52:37).

## What the source contains

One query (`serviceName=ecs`) returns 690 rows in two pages of 500:

- 684 compute rows (`productSection = main`, `productFamily = Compute`).
  Each is one flavor with one operating system in one region, for example
  `OTC_S3M1_LI` = `s3.medium.1` with Open Linux in `eu-de`.
- 6 rows of Elastic Volume Service disk prices (`productSection =
  storage`) that the calculator shows next to ECS.

Flavor families: `s2`, `s3`, `s7n` and `s9`, each in vCPU:RAM ratios 1:1,
1:2 and 1:4. Operating systems: Open Linux, Oracle Linux, SUSE Linux, SUSE
for SAP, Red Hat Linux and Windows. All prices are in EUR. No row is tiered
(`idGroupTiered` is empty, `fromOn` is 1 and `upTo` is 999999999999 on every
row) and no row has `isMRC = true`.

Each compute row carries seven prices:

| Column | Meaning |
|---|---|
| `priceAmount` with `unit = h` | Pay-per-use price per hour. The pricing models page says usage is recorded every second and invoiced in hours, and only while the VM runs. |
| `R12`, `R24`, `R36` | Monthly fee of a reserved package with a 12, 24 or 36 month term, paid monthly. |
| `RU12`, `RU24`, `RU36` | Price of the same package paid up front, published as an amount per month. |
| any of the six = `0.000000` | That package is not offered for this row. |

Two checks back the upfront reading. Every one of the 1,620 non-zero `RU`
values, multiplied by its term in months, lands within a twentieth of a
cent of a whole number of cents (for example `19.541667 x 24 = 469.000008`),
which is what a per-month split of a round upfront amount looks like. And
`RU` is always between 70% and 100% of the matching `R`, which fits the
pricing page's statement that upfront gives the biggest discount.

36-month packages exist for all 252 `s9` rows and one `s3` row. The pricing
models page mentions only 12 and 24 months; the connector follows the data.
That `s3` row, `OTC_S3XL2_WI` in `eu-de`, looks like a source error: its
36-month monthly fee (177.00) is higher than its 12-month fee (154.41), and
it has no 36-month upfront price. The connector reports it as published.

## Region coverage

The API returns ECS prices for `eu-de` (400 rows) and `eu-nl` (290 rows).
For `eu-ch2` (the Swiss region named in the task) it returns no ECS rows,
although the same API does list `eu-ch2` prices for 14 other services such
as OBS and KMS. So the connector emits no `eu-ch2` records. Swiss ECS prices
would need a different source, which I did not find in public form.

## Mapping

| Canonical field | Value |
|---|---|
| `Provider` | `otc` |
| `Product` | `Elastic Cloud Server` |
| `SKU` | `_idGroup`, e.g. `OTC_S3M1_LI`. The same flavor and OS share a SKU across regions; the region tells them apart. |
| `ProviderProductID` | `productId` (`ELASTIC CLOUD SERVER (BUNDLED)`) |
| `ProviderSKUID` | Row `id`, e.g. `OTC_S3M1_LI-eu-nl`. Unique per row. |
| `Region` | `region` as published (`eu-de`, `eu-nl`) |
| `PurchaseModel` | `on_demand` for `priceAmount`; `reserved` for the six package columns |
| `BillingUnit` | `hour` for pay-per-use; `month` for reserved packages |
| `PricingDimension` | `instance_usage`, `reserved_package_monthly` or `reserved_package_upfront` |
| `Dimensions` | `flavor`, `flavor_family`, `vcpus`, `memory_gib`, `operating_system`; reserved records add `term_months` and `payment_option` (`monthly` or `upfront`) |
| `Price` | Exact decimal from the source string, six decimals kept, currency from `currency` |
| `Tier` | Not set; no row is tiered |
| `Source` | Type `otc_price_calculator_api`; URL is the ECS query without paging parameters |
| `Attributes` | `product_name`, `product_category`, `os_unit` (original label), `source_unit`, `source_price` (original string), `id_group`, `service_parameter`, `description`; reserved records add `price_basis`, and upfront records add `derived_upfront_total` |

A row with four offered packages becomes five records; an `s9` row becomes
seven. The live data gives 684 pay-per-use records and 3,241 reserved ones.

### Price strings

The API mixes German and English number formats in the same response:
`0,051175 EUR`, `1.201,000000 EUR`, `2.540000 EUR` and `1,434.000000 EUR`
all occur. Every value has exactly six decimals, so the separator before the
last six digits is the decimal mark and any other separator groups
thousands. The parser requires that shape, rejects a string that uses the
same character for both, and checks the currency suffix against the row's
`currency`. It never goes through floating point. All 4,788 compute price
strings in the live data parse this way.

### Operating system

`operating_system` is the `osUnit` label in lower case with words joined by
underscores (`Open Linux` to `open_linux`, `SUSE for SAP` to
`suse_for_sap`). A label the connector has not seen still maps the same way
instead of being dropped. The original label is kept in `os_unit`. The
licence cost is part of the published price ("BUNDLED"); the source does not
split it out.

## Decisions and assumptions

- Upfront packages are stored as the published monthly amount, so the price
  is the provider's number, not one I computed. `derived_upfront_total` is
  that amount times the term, rounded to cents, and is marked as derived.
  The connector fails if a product is not within a twentieth of a cent of a
  whole cent, since that would mean the reading is wrong. The pricing page
  describes the upfront amount as billed at the start but is unclear whether
  a 24 or 36 month term is billed once or once a year; the total is what the
  whole term costs either way.
- Zero package prices are skipped, not stored as free packages.
- The EVS disk rows are out of scope. They belong to the EVS service and
  have their own connector task.
- The connector fails instead of guessing when an in-scope row has an empty
  required field, a unit other than `h`, `isMRC = true`, a tier, a zero
  pay-per-use price, an unreadable price string or a currency mismatch.
  Silent skipping would hide a change in the source.
- Paging uses `limitFrom` and `limitMax=500` until the number of rows equals
  `stats.count` from the first page. A page with no rows before that, a
  change in `stats.count` between pages, or more rows than reported is an
  error.

## What the schema cannot hold

- Whether an upfront payment is due once or yearly for terms over a year.
  The source does not say; see above.
- Reserved packages are tied to a flavor and region, not to one VM, and are
  billed whether or not a VM runs. That rule is in the pricing page text, not
  in any field.
- Pay-per-use is metered per second and invoiced in hours. `BillingUnit` is
  `hour`; the per-second metering is described here only.
- Stopped VMs still pay for disks and IPs. Those are other services.

## Limitations

- No `eu-ch2` prices, as explained above.
- The source lists general purpose families only (`s2`, `s3`, `s7n`, `s9`).
  Other ECS families such as memory-optimised or GPU flavors do not appear in
  the API, so they are not covered.
- For 8 SUSE for SAP rows, the 12-month package's monthly fee is slightly
  above 730 hours of pay-per-use (up to 1.1% above), and one `s3` row has
  the odd 36-month price noted above. The connector reports the published
  numbers and does not correct them.
- The connector reads public list prices, not negotiated or customer prices.
- The API serves a cached copy (`cachedAt`); prices can lag the website.

## Fixture

`testdata/ecs.json` is a real API response cut down to 15 of the 690 rows.
The rows are copied unchanged from the live response (a SHA-256 of the rows
matched the browser's copy); only `stats` was edited to match the shorter
list and the unused `columns`, `pagination`, `filters` and `services`
sections were removed. The rows cover:

- `s3.medium.1` in `eu-de` with all six operating systems;
- `s3.medium.1` Linux and Windows in `eu-nl`;
- `s9.medium.4` Linux in both regions, with all six packages;
- `s9.8xlarge.4` Windows (English thousands separators) and
  `s3.8xlarge.1` Windows (German thousands separators);
- one `s2` and one `s7n` row;
- one EVS storage row, which must be skipped.

## Tests

```
go test ./connectors/otc/ecs/
make check
```

The tests cover the contract helper, record counts, field mapping,
operating system and region distinctions, every reserved option, the skipped
36-month packages, the skipped EVS row, both number formats, the upfront
total, record key uniqueness, input order independence, paging against a
test server (four pages), short pages, a changing total, API error codes,
HTTP errors, network errors, malformed JSON, an empty result, a paged
capture passed as a single payload, context cancellation, and every
rejection rule above. No test calls the live API.

## AI assistance

I used Claude to help write the code, tests and this document.
