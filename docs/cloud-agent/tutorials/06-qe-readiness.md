# Tutorial 6: Release readiness with the QE agent

**Scenario.** Acme Retail's storefront 1.15 is planned for release. The QE lead
wants a quality verdict from the last four CI runs, coverage and open defects,
and wants infrastructure checked in the same answer.

The QE agent measures **quality metrics** from files your tools already
produce. It is not tied to any test-management product.

## Inputs

| Input | Format | Example |
|---|---|---|
| Test runs, oldest first | JUnit XML (any framework) | `junit-build-410.xml` to `junit-build-413.xml` |
| Coverage | Cobertura XML, LCOV or a Go cover profile | `coverage.lcov` |
| Coverage on main | a percent | `78` |
| Defects | JSON exported from your tracker | `defects.json` |

## Run it

```sh
cd examples/cloud-agent/acme-retail
opsrelease qe review \
  --junit junit-build-410.xml --junit junit-build-411.xml \
  --junit junit-build-412.xml --junit junit-build-413.xml \
  --coverage coverage.lcov --baseline 78 --defects defects.json
```

Exit code 6 when the quality gate fails.

## What you get

> This release does not meet the quality gate. Quality score 45/100. Pass rate
> 83.3% over 8 tests, 1 flaky. Coverage 76.0%. Open defects: 1 critical, 1 high.

Blocking: one failing test, coverage down 2 points against main (1 allowed),
one open critical defect. The advice, in order:

1. Quarantine and fix the flaky test `checkout.CheckoutTest.applies voucher`:
   it passed and failed in turn across the four runs.
2. Fix `search.SearchTest.filters by price`, which fails in the latest runs
   (a regression, not flakiness).
3. Add tests for the new code.
4. Focus testing on checkout, which has the most open defects.
5. 40% of defects were found in production: add end-to-end tests.
6. The slowest test takes 48 seconds.

Metrics also include mean time to resolve defects, escape rate, slowest
tests and coverage hotspots.

## Readiness: quality plus infrastructure

The `qe.readiness` skill asks the cloud agent for a scan in the same call
(see [tutorial 8](08-agent-to-agent.md)). The release is **ready** only if the
quality gate passes **and** the scan has no critical or high security finding
and no critical vulnerability.

```sh
curl -X POST .../api/engagements/acme-retail-storefront-move-to-cloud/cloud-agent/skills/qe.readiness \
  -H 'X-Requested-With: fetch' -d '{"quality": {...}, "cloud": {"plans": {...}}}'
```

## Gate defaults

Pass rate 100%, coverage may drop at most 1 point, at most 3 open high
defects and no open critical defect, at most 5 flaky tests. Change them in
the `gate` field.
