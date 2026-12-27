# AGENTS.md

OVH dedicated server stock watcher. Go, stdlib + `trick77/toolkit` (notify, llmwire), SQLite (ncruces, kit
migrate). Page: `html/template` + one inline script, no framework: SSE live swap (user: the 60 s reload jumped).

## OVH API facts (measured 2026-11)

- All public, no auth. `eu.api.ovh.com/v1/dedicated/server/datacenter/availabilities` lists every DC worldwide
  (~4 MB, 256 planCodes). Answers `[]` to a planCode it doesn't know: an empty list is treated as a failed poll.
- Availability values: `1H-low`, `1H-high`, `72H` orderable; `unavailable`, `unknown`, `comingSoon` not.
- Prices: `/order/catalog/public/{eco,baremetalServers}?ovhSubsidiary=FR`, 13 + 22 MB, refetched every 6h.
  Unit 1e-8 EUR, net of VAT. No Swiss subsidiary. Mode `default`, interval 1 `renew` = monthly, interval 0
  `installation` = setup.
- Variant price = plan + addon per spec family (memory, storage, system-storage) + default of every other mandatory
  family (bandwidth, vrack). Addon code = spec + `-` + plan suffix, suffix is NOT always the planCode
  (`ram-64g-ecc-2133-24sk20` for plan `24sk202`).
- Availability RAM speed may disagree with the catalog (KS-1-B: 2133 vs 2400): fallback to the single addon of the same
  size. ~2% of variants stay unpriced: configs the catalog doesn't sell (24sk50-v1 2x4000sa, 27skle03 64g, noraid-0
  Scale/HCI). Unpriced never matches `price_max_eur`.
- KS-LE, Scale, HGR plans have no CPU in `invoiceName`; `products[]` (by the plan's `product`) has it in
  `description` ("2x AMD Epyc 9354", "1x …") and `blobs.technical.server.cpu` (cores, threads, number).
- Only Kimsufi has a per-server order page: `eco.ovhcloud.com/fr/kimsufi/<name lowercased>/`, all 22 KS names 200,
  unknown names 404. So you Start's `/fr/so-you-start/` 404s.

- `internal/ovh/cpus.json`: PassMark figures by hand; the catalog's `score` is missing on some products and outdated.
  A new CPU shows `?` until added. Invoices spell one chip several ways: `cpuKey` normalizes.

## History (why)

- Starts with the deploy. Nothing before the first catalog: `Wanted` needs CPU/price, spans would start late.
- A pause over 3 intervals + 5 min ends every streak and span (must not claim stock nobody saw; slack: a hanging
  catalog takes 2×90 s). A span that starts unseen (first poll after a start, gap) logs no "in".
- Spans for every pair (user: a new wish must not wait weeks; ≤ 0.3 in-scope only). Page/log/digest read
  in-scope: wanted or *just above* (one rule missed narrowly: price ≤ +10 %, RAM one step, disk ≤ 10 %). Before
  `AllSince`: no data. Kept 90 d (shortening deletes history for good). Price chart rejected (user).
- Style: ../trakk's Warm Editorial dark (user). Pills = states/DCs; product code muted mono, no pill; code + cores on
  a cell's 2nd line; cart after the name (phone: right edge), only when orderable, none in Activity; app icon on
  trakk's chip. Activity = stock log + pushes + digests, one line each (all user).
- Top menu, not one long page (user: too much vertically), styled like ../trakk's (user). Views Overview, History, Wishes, Catalog on
  real paths, all of one depth: URLs are relative, a proxy may serve the page under a sub-path. Overview = stock +
  latest activity. Count only for stock (mock chosen by user, 2026-12). Sold out is grey, not red: normal state, red
  hid the restocks. No stat tiles: they repeated the table (mock approved by user, 2026-12).

## Storage (why)

- `data/app.db`, one tx per poll, only the diff (user: only changes; 19.5k pairs, 5.7k in stock, 2026-11). Schema:
  `docs/schema.md`, generated.
- ≤ 0.3 JSON imported once (`internal/store/legacy.go`); drop it once prod ran 0.4. Variants with a span before
  `AllSince` were in scope then: tracked from `Since` (else their history reads as no data).

## LLM (internal/predict, why)

- Only the Sunday digest + `-wish`; package name `predict` kept.
- Restock prediction removed 2026-12 (user: slots follow no deterministic pattern). Live after ~4 weeks: 24 history
  blocks, 0 LLM patterns, 18× "none found so far", "Next likely" tile never shown; 6 arithmetic tendencies, 2-4 h
  windows catching 1/3-2/3 of restocks, two at 17 % and 23 % chance of being random. Don't bring a forecast back: the
  page describes (restock count, median stay, last seen), it does not predict.
- GLM 5.3 flash in prod (z.ai). Never a paid run without the user's yes per run.
- "Almost" is arithmetic, no LLM. Digest figures checked against the data; one unknown number → plain list.

## Push logic (why)

- State holds evented (fqn, dc) pairs, not the last snapshot: a wish added later must fire for stock already there.
- Events, not pushes (user): restocks + digests are events, delivered or not. No channel → evented anyway, a
  channel added later sends nothing for stock already there. None took it → resent on the same event, one push per
  poll with the fresh pairs (a hanging channel would stall the poll per event); partly taken never.
- No decision before the first catalog: price/CPU wishes would fail, drop their pairs, and re-push once it loads.
- Sold out sends nothing (user choice).
- Start test push like ../trakk (user), channels without `!`. Per channel quiet 10 min (restart loop); failed never.

## Repo

- Commit subjects + PR titles: Go style `area: what` (e.g. `watch: drop sold-out pairs`), gated by ship; release
  notes group by area.
- Fresh clone: `make hooks` before the first push (no Makefile: `go run github.com/trick77/ship@master hooks`; check, conform and init install it too); without the pre-push hook a push skips the gate.
- Name OVH restock (ovh-availability-check until 0.2.1). README screenshot: seeded sample data.

## User choices

- Watched DCs: France (rbx, sbg, gra, Paris 3-AZ) + Poland (waw); `fra` explicitly excluded.
- Page read-only, no login, no test-push button (would let anyone with the URL push); test via `-notify-test`.
