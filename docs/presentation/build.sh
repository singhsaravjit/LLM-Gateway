#!/usr/bin/env bash
# Build docs/presentation/slides.pdf from slides.html with headless Chrome.
# Set CHROME if Chrome is not in the default macOS location.
set -euo pipefail
cd "$(dirname "$0")"
CHROME=${CHROME:-"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
"$CHROME" --headless=new --disable-gpu --allow-file-access-from-files --no-pdf-header-footer \
  --print-to-pdf="$PWD/slides.pdf" "file://$PWD/slides.html" 2>/dev/null
echo "wrote docs/presentation/slides.pdf"
