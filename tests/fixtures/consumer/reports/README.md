# Shared report schemas

Use these handwritten rows declarations of the result structs with
`rows.Select` and `rows.Map`/`MapSelected`:

| Result | Schema |
| --- | --- |
| UserSummary | UserSummaries |
| BuyerTotals | BuyerTotalRows |
| OrderSummary | OrderSummaries |
| ReferralRow | ReferralRows |
| UserPair | UserPairs |
| OrderBuyerRow | OrderBuyerRows |
| ReferralOrderRow | ReferralOrderRows |
| LocationRow | LocationRows |
| UserOrderStats | UserOrderStatsRows |
| ScalarReport | ScalarReports |

`UserSummary.Email` has the `contact_email` SQL alias. Nullable fields,
model-owned IDs, enum codecs and exact decimal aggregates keep their types.
The handwritten schemas above are the SQL entry points for all ten results.
