#!/usr/bin/env python3
"""
Westpac AU eStatement parser - entry-grouping by glyph geometry.

The layout (confirmed against Westpac AU eStatements):
  DATE | TRANSACTION DESCRIPTION | DEBIT | CREDIT | BALANCE
  - money columns are right-aligned,
  - an entry spans 2-3 physical lines and its money sits on the LAST line,
  - an entry can be split across a page break,
  - description text can contain decoy amounts ("Usd 9.99 ... Aud $0.39"),
  - credit/debit are positive values in separate columns, never signed.

Design decisions that matter:
  1. Read glyph coordinates (pdftotext -bbox-layout), not fixed-width text.
     Character slicing breaks the moment the font or column width changes;
     x/y coordinates are what the bank actually drew.
  2. An entry's amount is only ever a token whose x-position falls under one
     of the three money column headers. That single rule defeats the decoys.
  3. Sign comes from the column (debit/credit), and is then CHECKED against
     the running balance. Disagreement is a parse error, not a guess.
  4. Completeness is proven, not assumed: opening + credits - debits = closing.

Usage: python3 westpac_parser.py [statement.pdf]
"""
import re
import subprocess
import sys
from dataclasses import dataclass, field
from decimal import Decimal
from pathlib import Path
from xml.etree import ElementTree as ET

MONEY_RE = re.compile(r"\$?-?(?:\d{1,3}(?:,\d{3})*|\d+)\.\d{2}$")
DATE_RE = re.compile(r"^(\d{1,2})/(\d{1,2})/(\d{2,4})$")
# Summary rows look like a date-less "Opening balance ... 42,700.00".
SUMMARY_RE = re.compile(r"^(opening balance|total credits|total debits|closing balance)\b", re.I)


@dataclass
class Word:
    text: str
    x0: float
    x1: float
    y: float

    @property
    def money(self):
        return MONEY_RE.match(self.text.replace("$", "").replace(",", "")) is not None


@dataclass
class Line:
    page: int
    words: list[Word]

    @property
    def text(self):
        return " ".join(w.text for w in self.words)

    @property
    def y(self):
        return self.words[0].y

    def in_x(self, x0, x1):
        return [w for w in self.words if w.x0 >= x0 and w.x1 <= x1]


@dataclass
class Txn:
    date: str
    description: str
    amount: Decimal                    # signed: +ve money in, -ve money out
    balance: Decimal | None = None
    page: int = 0
    lines: list = field(default_factory=list)

    @property
    def key(self):
        return (self.date, " ".join(self.description.upper().split()), str(self.amount))

    def __repr__(self):
        return f"Txn({self.date} {self.amount:>10} bal={self.balance} {self.description[:40]!r})"


def run_pdftotext(pdf: Path) -> str:
    out = subprocess.run(
        ["pdftotext", "-bbox-layout", str(pdf), "-"],
        capture_output=True, text=True, check=True)
    if not out.stdout.strip():
        raise SystemExit("no text layer: this PDF is a scan, needs OCR instead")
    return out.stdout


NS = "{http://www.w3.org/1999/xhtml}"


def read_rows(xml: str, tol: float = 3.0) -> list["Line"]:
    """Group glyphs into visual rows by y-coordinate.

    pdftotext's own <line>/<block> grouping cannot be trusted: one drawn text
    run becomes its own block, so a table row whose cells are separate runs
    arrives as several <line> elements at the same y. Clustering on y with a
    small tolerance reconstructs the row as the bank actually laid it out.
    """
    root = ET.fromstring(xml)
    rows: list[Line] = []
    for pno, page in enumerate(root.iter(f"{NS}page"), start=1):
        words = [
            Word(text=(w.text or "").strip(),
                 x0=float(w.get("xMin")), x1=float(w.get("xMax")),
                 y=float(w.get("yMin")))
            for w in page.iter(f"{NS}word")
        ]
        words = [w for w in words if w.text]
        words.sort(key=lambda w: (w.y, w.x0))
        current: list[Word] = []
        for w in words:
            if current and abs(w.y - current[0].y) > tol:
                rows.append(Line(page=pno, words=sorted(current, key=lambda w: w.x0)))
                current = []
            current.append(w)
        if current:
            rows.append(Line(page=pno, words=sorted(current, key=lambda w: w.x0)))
    return rows


@dataclass
class Columns:
    """Money column bands, learned from one header line."""
    debit: tuple
    credit: tuple
    balance: tuple

    @classmethod
    def from_header(cls, line: Line):
        found = {}
        for w in line.words:
            up = w.text.upper()
            if up in ("DEBIT", "DEBITS"):
                found["debit"] = (w.x0, w.x1)
            elif up in ("CREDIT", "CREDITS"):
                found["credit"] = (w.x0, w.x1)
            elif up == "BALANCE":
                found["balance"] = (w.x0, w.x1)
        if len(found) != 3:
            return None
        return cls(**found)

    def band(self, w: Word, tol: float = 6.0):
        """Which money column right-edge does this word sit on? None if none.

        Money is right-aligned EXACTLY at its column's right edge, so the
        correct test is proximity to that edge - not a left-anchored band.
        A band wide enough for the widest amount would overlap the neighbouring
        column, so a shifted layout silently steals an amount. Nearest-edge
        with a small tolerance is scale-invariant and keeps decoy figures
        (which sit in the description column) unclaimed.
        """
        best, best_d = None, tol
        for name in ("balance", "credit", "debit"):
            d = abs(w.x1 - getattr(self, name)[1])
            if d <= best_d:
                best, best_d = name, d
        return best


def parse(pdf: Path):
    """Parse one eStatement into transactions.

    Real Westpac AU statements put the summary on the same page as the table,
    print the table header once, and include dated pseudo-rows
    ('STATEMENT OPENING BALANCE', 'CLOSING BALANCE') that are not transactions.
    """
    rows = read_rows(run_pdftotext(pdf))

    txns: list[Txn] = []
    warnings: list[str] = []
    summary: dict[str, Decimal] = {}
    cols: Columns | None = None
    in_table = False
    pending: Txn | None = None

    for row in rows:
        text = row.text.strip()
        if not text:
            continue

        # A money header can appear on any page and re-defines the geometry.
        header = Columns.from_header(row)
        if header:
            cols, in_table = header, True
            continue

        # Summary block is labelled, not laid out in columns - read it by text
        # and in either order ('Opening Balance $0.00' or 'Opening balance  ... 42,700.00').
        m = SUMMARY_RE.search(text)
        if m:
            amts = [w for w in row.words if w.money]
            if amts:
                summary[m.group(1).lower()] = dec(amts[-1].text)
            continue

        if not in_table or cols is None:
            continue                      # marketing/preamble before the table

        if re.search(r"(Please check all entries|Page \d+ of \d+)", text, re.I):
            continue

        # Dated non-transactions inside the table.
        if re.match(r"^\s*\d{1,2}/\d{1,2}/\d{2,4}\s+(STATEMENT OPENING BALANCE|"
                    r"OPENING BALANCE|CLOSING BALANCE)\s", text, re.I):
            continue

        money_words = [(cols.band(w), w) for w in row.words if w.money]
        money_words = [(where, w) for where, w in money_words if where]

        date_w = row.words[0]
        has_date = bool(DATE_RE.match(date_w.text))

        desc = " ".join(w.text for w in row.words
                        if not (w.money and cols.band(w))
                        and not (has_date and w is date_w)).strip()

        if has_date and pending is not None:
            warnings.append(f"entry never got a money line: {pending!r}")
            txns.append(pending)
            pending = None

        if has_date:
            pending = Txn(date=iso(date_w.text), description=desc,
                          amount=Decimal(0), page=row.page, lines=[text])
            if not money_words:
                continue
        elif pending is None:
            continue
        else:
            if desc:
                pending.description = f"{pending.description} {desc}".strip()
            pending.lines.append(text)
            if not money_words:
                continue

        by_col: dict[str, Word] = {}
        for where, w in money_words:
            by_col.setdefault(where, w)
        if "balance" in by_col:
            pending.balance = dec(by_col["balance"].text)
        amt_word = by_col.get("credit") or by_col.get("debit")
        if amt_word is None:
            warnings.append(f"money line carried only a balance: {pending!r}")
        else:
            magnitude = dec(amt_word.text)
            pending.amount = magnitude if "credit" in by_col else -magnitude
        txns.append(pending)
        pending = None

    if pending is not None:
        warnings.append(f"dangling entry at end of document: {pending!r}")
        txns.append(pending)

    return txns, warnings, summary


def dec(s: str) -> Decimal:
    return Decimal(s.replace("$", "").replace(",", "").strip())


def iso(raw: str) -> str:
    d, m, y = DATE_RE.match(raw).groups()
    y = y if len(y) == 4 else "20" + y
    return f"{y}-{int(m):02d}-{int(d):02d}"


def verify(txns, summary) -> list[str]:
    """Three independent checks. Any failure means: do not reconcile."""
    out = []
    opening, closing = summary.get("opening balance"), summary.get("closing balance")
    if opening is None or closing is None:
        return ["FAIL  opening/closing balance not found - completeness unprovable"]

    credits = sum((t.amount for t in txns if t.amount > 0), Decimal(0))
    debits = -sum((t.amount for t in txns if t.amount < 0), Decimal(0))
    if closing - opening != credits - debits:
        out.append(f"FAIL  movements {credits - debits} != closing - opening {closing - opening}")
    else:
        out.append(f"PASS  movements {credits - debits} == closing - opening")

    if "total credits" in summary and summary["total credits"] != credits:
        out.append(f"FAIL  credits {credits} != printed total {summary['total credits']}")
    if "total debits" in summary and summary["total debits"] != debits:
        out.append(f"FAIL  debits {debits} != printed total {summary['total debits']}")
    if "total credits" in summary and "total debits" in summary:
        if summary["total credits"] == credits and summary["total debits"] == debits:
            out.append("PASS  per-column totals match the printed summary")

    run = opening
    drift = 0
    for i, t in enumerate(txns):
        run += t.amount
        if t.balance is not None:
            if t.balance != run:
                drift += 1
                if drift <= 5:
                    out.append(f"FAIL  row {i} running balance {run} != printed {t.balance}"
                               f"  ({t!r})")
                run = t.balance
    if not drift:
        out.append("PASS  running balance agrees on every row, page break included")
    return out


def upsert(existing, incoming):
    index = {t.key: t for t in existing}
    added = dupes = 0
    for t in incoming:
        if t.key in index:
            dupes += 1
            continue
        index[t.key] = t
        added += 1
    return list(index.values()), added, dupes


if __name__ == "__main__":
    pdf = Path(sys.argv[1] if len(sys.argv) > 1 else Path(__file__).parent / "westpac_au_statement.pdf")
    txns, warnings, summary = parse(pdf)

    print(f"{pdf.name}: {len(txns)} transactions\n")
    for t in txns:
        print(f"  {t.date}  {t.amount:>10}  bal={str(t.balance):>10}  {t.description[:52]}")
    print()
    for line in verify(txns, summary):
        print(" ", line)
    for w in warnings:
        print("  WARN", w)
    merged, _, dupes = upsert(txns, txns)
    print(f"\n  idempotency: re-ingested same file -> {len(merged)} rows, {dupes} absorbed")
