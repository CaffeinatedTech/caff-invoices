#!/usr/bin/env python3
"""
Tests for the Westpac AU eStatement parser.

Two kinds of test:
  * layout robustness - regenerate the same statement with a different column
    geometry / leading and assert the parse still reconciles. Columns are
    learned from the page header, so these should pass without code changes.
  * integrity - sabotage a correct parse and assert verify() rejects it. A
    parser that cannot be proven wrong cannot be trusted.

    python3 -m pytest test_westpac_parser.py -q      (or: python3 test_westpac_parser.py)
"""
import importlib
import pathlib
import sys
from decimal import Decimal

HERE = pathlib.Path(__file__).parent
sys.path.insert(0, str(HERE))

import make_fixture as mf
import westpac_parser as wp

BASE_COL = {"date": 40, "desc": 145, "debit": 420, "credit": 490, "balance": 565}
PDF = HERE / "westpac_au_statement.pdf"


def build(**changes):
    for attr in ("COL", "LEADING", "TOP"):
        if attr in getattr(build, "_saved", {}):
            setattr(mf, attr, build._saved[attr])
    build._saved = {
        "COL": dict(mf.COL), "LEADING": mf.LEADING, "TOP": mf.TOP,
    }
    mf.COL.clear()
    mf.COL.update(BASE_COL)
    mf.LEADING, mf.TOP = 11.0, 758
    for k, v in changes.items():
        if k == "col":
            mf.COL.update(v)
        else:
            setattr(mf, k, v)
    mf.build()


def parsed():
    importlib.reload(wp)
    return wp.parse(PDF)


def failures(txns, summary):
    return [c for c in wp.verify(txns, summary) if c.startswith("FAIL")]


# ------------------------------------------------------------------ parsing

def test_baseline_reconciles():
    txns, warnings, summary = parsed()
    assert failures(txns, summary) == []
    assert len(txns) == 11


def test_money_and_signs():
    txns, _, _ = parsed()
    got = {(t.date, t.amount) for t in txns}
    assert ("2026-08-01", Decimal("-126.80")) in got     # debit
    assert ("2026-08-03", Decimal("980.00")) in got      # credit
    assert ("2026-08-31", Decimal("-15.00")) in got      # fee


def test_entry_split_across_page_break():
    """The payable credited 4800.00 has its money line at the top of page 2."""
    txns, _, _ = parsed()
    payroll = [t for t in txns if t.amount == Decimal("4800.00")]
    assert len(payroll) == 1
    assert "PAYROLL" in payroll[0].description
    assert "PENSION" in payroll[0].description


def test_multi_line_descriptions_are_joined():
    txns, _, _ = parsed()
    osko = [t for t in txns if "OSKO" in t.description][0]
    assert "REF INV-2026-041" in osko.description


def test_decoy_amounts_in_description_are_ignored():
    """Foreign card text carries 'Usd 9.99' and 'Aud $0.39' in the row's text."""
    txns, _, _ = parsed()
    hotel = [t for t in txns if "HOTEL" in t.description][0]
    assert hotel.amount == Decimal("-15.42")
    assert not any(t.amount in (Decimal("9.99"), Decimal("0.39")) for t in txns)


# ------------------------------------------------------- layout robustness

def test_shifted_columns():
    for dx in (10, 25, 40):
        build(col={k: v + dx for k, v in BASE_COL.items()})
        txns, _, summary = parsed()
        assert failures(txns, summary) == [], f"failed at +{dx}pt"


def test_redesigned_geometry():
    build(col={"date": 55, "desc": 165, "debit": 430, "credit": 505, "balance": 575})
    txns, _, summary = parsed()
    assert failures(txns, summary) == []
    assert len(txns) == 11


def test_different_leading():
    for leading in (9.5, 13.0):
        build(LEADING=leading)
        txns, _, summary = parsed()
        assert failures(txns, summary) == [], f"failed at leading {leading}"


# ------------------------------------------------------------- integrity

def _replace(txns, i, **kw):
    out = list(txns)
    t = out[i]
    out[i] = wp.Txn(kw.get("date", t.date), kw.get("description", t.description),
                    kw.get("amount", t.amount), kw.get("balance", t.balance), t.page)
    return out


def test_sign_flip_is_caught():
    txns, _, summary = parsed()
    bad = _replace(txns, 3, amount=-txns[3].amount)
    assert failures(bad, summary)


def test_missing_row_is_caught():
    txns, _, summary = parsed()
    assert failures(txns[:4] + txns[5:], summary)


def test_duplicated_row_is_caught():
    txns, _, summary = parsed()
    assert failures(txns + [txns[2]], summary)


def test_one_cent_error_is_caught():
    txns, _, summary = parsed()
    bad = _replace(txns, 5, amount=txns[5].amount + Decimal("0.01"))
    assert failures(bad, summary)


# ------------------------------------------------- real statement (regression)

REAL = HERE / "fixtures" / "westpac_au_real_sample.pdf"


def test_real_westpac_statement_parses():
    """A genuine Oct-2026 'Westpac Business One' eStatement, PII kept local only.

    Guards the layout facts that only a real document reveals:
      - summary above the table, printed with $ and +/- signs,
      - table header printed once, on page 1 only,
      - dated 'STATEMENT OPENING BALANCE' / 'CLOSING BALANCE' rows that are
        not transactions,
      - a decoy interest-rate table containing 0.00 figures before the header.
    """
    if not REAL.exists():
        return                      # fixture is gitignored; skip when absent
    importlib.reload(wp)
    txns, warnings, summary = wp.parse(REAL)

    assert summary["opening balance"] == Decimal("0.00")
    assert summary["closing balance"] == Decimal("100.00")
    assert len(txns) == 1, [t for t in txns]
    assert txns[0].amount == Decimal("100.00")
    assert "Osko" in txns[0].description
    assert not [w for w in warnings if "never got a money line" in w]
    assert failures(txns, summary) == []


# ------------------------------------------------------------- idempotency

def test_reingest_is_idempotent():
    txns, _, _ = parsed()
    merged, added, dupes = wp.upsert(txns, txns)
    assert len(merged) == len(txns) and added == 0 and dupes == len(txns)


def test_overlapping_statements_merge_cleanly():
    """Same month fed twice, plus one extra day from the next period."""
    txns, _, _ = parsed()
    extra = wp.Txn("2026-09-01", "EFTPOS BUNNINGS", Decimal("-50.00"), None, 2)
    merged, added, dupes = wp.upsert(txns, txns + [extra])
    assert len(merged) == len(txns) + 1
    assert added == 1 and dupes == len(txns)


if __name__ == "__main__":
    tests = [(n, f) for n, f in sorted(globals().items()) if n.startswith("test_")]
    failed = 0
    for name, fn in tests:
        try:
            fn()
            print(f"  PASS  {name}")
        except AssertionError as e:
            failed += 1
            print(f"  FAIL  {name}  {e}")
        except Exception as e:
            failed += 1
            print(f"  ERROR {name}  {type(e).__name__}: {e}")
    build()                      # leave a clean fixture behind
    print(f"\n{len(tests) - failed}/{len(tests)} passed")
    sys.exit(1 if failed else 0)
