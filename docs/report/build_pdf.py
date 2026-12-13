#!/usr/bin/env python3
"""Build a PDF from a Markdown report with headless Chrome.

    pip install markdown
    python3 docs/report/build_pdf.py docs/report/EXPERIMENTS.md   # -> docs/report/EXPERIMENTS.pdf
    python3 docs/report/build_pdf.py docs/report/REPORT.md --style full

Images are resolved relative to the Markdown file. `<img class="right">` floats a chart
to the right of the text in the compact style. Set CHROME to the Chrome binary if it is
not in the default macOS location.
"""
import os
import pathlib
import re
import subprocess
import sys
import tempfile

import markdown

CHROME = os.environ.get("CHROME", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")

COMPACT = """
@page { size: Letter; margin: 0.5in 0.55in; }
body { font-family: -apple-system, Helvetica, Arial, sans-serif; font-size: 9.2pt; line-height: 1.32; color: #1a1a1a; }
h1 { font-size: 15pt; margin: 0 0 2px; } h1 + p { margin-top: 0; color: #444; }
h2 { font-size: 11pt; margin: 9px 0 3px; padding-bottom: 1px; border-bottom: 1px solid #ccc; clear: both; }
p { margin: 3px 0; } ul { margin: 2px 0 3px; padding-left: 16px; } li { margin: 1px 0; }
table { border-collapse: collapse; margin: 3px 0; font-size: 8.4pt; }
th, td { border: 1px solid #ccc; padding: 1px 5px; text-align: left; } th { background: #f2f2f2; }
code { font-family: Menlo, monospace; font-size: 8pt; }
img { display: block; max-width: 100%; max-height: 2.3in; margin: 3px auto; }
img.right { float: right; width: 44%; max-height: none; margin: 2px 0 3px 10px; }
"""

FULL = """
@page { size: Letter; margin: 0.7in; }
body { font-family: -apple-system, Helvetica, Arial, sans-serif; font-size: 10.5pt; line-height: 1.45; color: #1a1a1a; }
h1 { font-size: 20pt; } h2 { font-size: 15pt; border-bottom: 1px solid #ccc; padding-bottom: 3px; margin-top: 22px; }
h3 { font-size: 12pt; margin-top: 16px; }
table { border-collapse: collapse; margin: 8px 0; font-size: 9pt; width: 100%; }
th, td { border: 1px solid #ccc; padding: 3px 6px; text-align: left; vertical-align: top; } th { background: #f2f2f2; }
code { font-family: Menlo, monospace; font-size: 8.8pt; background: #f4f4f4; padding: 0 2px; }
pre { background: #f4f4f4; padding: 8px; font-size: 8.5pt; white-space: pre-wrap; }
img { max-width: 100%; display: block; margin: 8px auto; page-break-inside: avoid; }
blockquote { border-left: 3px solid #999; margin: 8px 0; padding: 2px 10px; color: #444; }
"""


def blank_line_before_lists(text):
    """GitHub renders a list right after a paragraph line; python-markdown needs a blank line."""
    out, fence = [], False
    item = re.compile(r"\s*([-*]|\d+\.)\s")
    for line in text.split("\n"):
        if line.startswith("```"):
            fence = not fence
        prev = out[-1] if out else ""
        if (not fence and item.match(line) and not line.startswith(" ") and prev.strip()
                and not item.match(prev) and not prev.startswith((" ", "|"))):
            out.append("")
        out.append(line)
    return "\n".join(out)


def main():
    src = pathlib.Path(sys.argv[1]).resolve()
    style = FULL if "--style" in sys.argv and sys.argv[sys.argv.index("--style") + 1] == "full" else COMPACT
    body = markdown.markdown(blank_line_before_lists(src.read_text()), extensions=["tables", "fenced_code", "sane_lists"])
    html = (f'<!DOCTYPE html><html><head><meta charset="utf-8"><base href="{src.parent.as_uri()}/">'
            f"<title>{src.stem}</title><style>{style}</style></head><body>{body}</body></html>")
    out = src.with_suffix(".pdf")
    with tempfile.NamedTemporaryFile("w", suffix=".html", delete=False) as f:
        f.write(html)
    subprocess.run([CHROME, "--headless=new", "--disable-gpu", "--allow-file-access-from-files",
                    "--no-pdf-header-footer", f"--print-to-pdf={out}", pathlib.Path(f.name).as_uri()],
                   check=True, stderr=subprocess.DEVNULL)
    os.unlink(f.name)
    pages = len(re.findall(rb"/Type\s*/Page[^s]", out.read_bytes()))
    print(f"wrote {out} ({pages} pages)")


if __name__ == "__main__":
    main()
