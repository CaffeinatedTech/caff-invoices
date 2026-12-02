#!/usr/bin/env python3
"""
Generate a realistic Westpac AU eStatement as a real PDF with a text layer.

PostScript is written by hand so every column sits at an exact x coordinate.
That is what makes the fixture honest:
  - money columns are right-aligned,
  - an entry spans 2-3 lines and its money is on the LAST line,
  - one entry is split across a page break (money line at the top of page 2),
  - one foreign-card entry carries decoy amounts inside its description text,
  - single-line entries exist where description and money share a line.

    python3 make_fixture.py            # -> westpac_au_statement.pdf
"""
import subprocess
from pathlib import Path

HERE = Path(__file__).parent
OUT = HERE / "westpac_au_statement.pdf"

COL = {"date": 40, "desc": 145, "debit": 420, "credit": 490, "balance": 565}
TOP = 758
LEADING = 11.0


def ps_escape(s: str) -> str:
    return s.replace("\\", r"\\").replace("(", r"\(").replace(")", r"\)")


class Page:
    def __init__(self):
        self.ops = []
        self.y = TOP

    def text(self, x, s, font="Courier", size=8, right=False):
        e = ps_escape(s)
        self.ops.append(f"/{font} findfont {size} scalefont setfont\n")
        if right:
            self.ops.append(
                f"({e}) stringwidth pop {x} exch sub {self.y} moveto ({e}) show\n")
        else:
            self.ops.append(f"{x} {self.y} moveto ({e}) show\n")

    def line_out(self, date="", desc="", debit=None, credit=None, balance=None):
        if date:
            self.text(COL["date"], date)
        if desc:
            self.text(COL["desc"], desc)
        if debit is not None:
            self.text(COL["debit"], f"{debit:,.2f}", right=True)
        if credit is not None:
            self.text(COL["credit"], f"{credit:,.2f}", right=True)
        if balance is not None:
            self.text(COL["balance"], f"{balance:,.2f}", right=True)
        self.y -= LEADING

    def left(self, s, font="Courier", size=8, dy=LEADING):
        self.text(COL["date"], s, font=font, size=size)
        self.y -= dy

    def gap(self, n=1):
        self.y -= LEADING * n

    def render(self):
        return "".join(self.ops) + "showpage\n"


def header_block(p, page_no, total):
    p.text(COL["date"], "Westpac Banking Corporation", font="Helvetica-Bold", size=11)
    p.y -= 14
    p.left("ABN 00 000 000 000", size=7)
    p.text(COL["balance"], f"Page {page_no} of {total}", size=7, right=True)
    p.y -= 4
    p.gap()
    p.left("BUSINESS CHEQUE ACCOUNT", size=9)
    p.left("MR A SAMPLE")
    p.left("1 EXAMPLE STREET")
    p.left("SYDNEY NSW 2000")
    p.gap()
    p.left("BSB 032-0001   ACCOUNT NUMBER 123456   STATEMENT NUMBER 42")
    p.left("Statement period  01 August 2026 to 31 August 2026")
    p.gap()


def table_header(p):
    p.text(COL["date"], "DATE")
    p.text(COL["desc"], "TRANSACTION DESCRIPTION")
    p.text(COL["debit"], "DEBIT", right=True)
    p.text(COL["credit"], "CREDIT", right=True)
    p.text(COL["balance"], "BALANCE", right=True)
    p.y -= LEADING


# date, [description lines], debit, credit, balance
ENTRIES = [
    ("01/08/26", ["EFTPOS BUNNINGS 4021 PENRITH"], 126.80, None, 42573.20),
    ("03/08/26", ["DEPOSIT ONLINE 2290481", "SMITH J INV 2210"], None, 980.00, 43553.20),
    ("03/08/26", ["OSKO PAYMENT FROM ACME PTY LTD", "REF INV-2026-041"], None, 3300.00, 46853.20),
    ("06/08/26", ["WITHDRAWAL ONLINE 1182734", "BPAY AGL SALES PTY LTD"], 212.45, None, 46640.75),
    ("09/08/26", ["DEBIT CARD PURCHASE", "XERO AUSTRALIA LTD"], 75.00, None, 46565.75),
    # decoy amounts inside the description text
    ("11/08/26", ["DEBIT CARD PURCHASE", "HOTEL NEW YORK Usa Usd 9.99 incl.",
                  "Foreign Txn Fee Aud $0.39"], 15.42, None, 46550.33),
    # this one straddles the page break
    ("18/08/26", ["DIRECT CREDIT", "PAYROLL J SMITH AND ASSOCIATES", "PENSION AUGUST"],
     None, 4800.00, 51350.33),
    ("18/08/26", ["PAYMENT TO ATO", "BAS Q4"], 1120.00, None, 50230.33),
    ("25/08/26", ["DEPOSIT ONLINE 2291004", "JONES K INV 2026-042 PART"], None, 1650.00, 51880.33),
    ("31/08/26", ["INTEREST PAID"], None, 2.35, 51882.68),
    ("31/08/26", ["MONTHLY ACCOUNT FEE"], 15.00, None, 51867.68),
]

OPENING, CREDITS, DEBITS, CLOSING = 42700.00, 10732.35, 1564.67, 51867.68


def emit_entry(p, e, money_only=False, desc_only=False):
    date, lines, debit, credit, balance = e
    if desc_only:
        p.line_out(date=date, desc=lines[0])
        for extra in lines[1:]:
            p.line_out(desc=extra)
        return
    if money_only:
        p.line_out(debit=debit, credit=credit, balance=balance)
        return
    # money on the LAST line, per Westpac layout
    p.line_out(date=date, desc=lines[0])
    for extra in lines[1:-1]:
        p.line_out(desc=extra)
    p.line_out(desc=lines[-1] if len(lines) > 1 else "",
               debit=debit, credit=credit, balance=balance)


def build():
    split = 6                      # entry index that straddles the page break
    pages = [Page(), Page()]

    for i, p in enumerate(pages):
        header_block(p, i + 1, len(pages))
        if i == 0:
            p.left("SUMMARY", size=9)
            for label, val in (("Opening balance", OPENING), ("Total credits", CREDITS),
                               ("Total debits", DEBITS), ("Closing balance", CLOSING)):
                p.text(COL["date"], label)
                p.text(COL["balance"], f"{val:,.2f}", right=True)
                p.y -= LEADING
            p.gap()
            p.left("ACCOUNT TRANSACTIONS", size=9)
        table_header(p)
        if i == 0:
            for e in ENTRIES[:split]:
                emit_entry(p, e)
            # begin the straddling entry but stop before its money line
            emit_entry(p, ENTRIES[split], desc_only=True)
        else:
            emit_entry(p, ENTRIES[split], money_only=True)
            for e in ENTRIES[split + 1:]:
                emit_entry(p, e)
        p.line_out(balance=None)
        p.y -= LEADING
        p.text(COL["date"],
               "Please check all entries on this statement and promptly inform Westpac "
               "of any possible error or unauthorised transaction.", size=6)

    ps = "%!PS\n" + "".join(p.render() for p in pages)
    tmp = HERE / "_fixture.ps"
    tmp.write_text(ps)
    subprocess.run(["ps2pdf", str(tmp), str(OUT)], check=True)
    tmp.unlink()
    print(f"wrote {OUT}")


if __name__ == "__main__":
    build()
