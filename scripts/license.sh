#!/bin/bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
HEADER_FILE="$SCRIPT_DIR/license_header.txt"

while IFS= read -r -d '' f; do
    if head -5 "$f" | grep -qE '^// Code generated .* DO NOT EDIT\.$'; then
        continue
    fi
    if ! head -20 "$f" | grep -q "Copyright"; then
        echo "添加版权声明: ${f#"$ROOT_DIR"/}"
        cat "$HEADER_FILE" "$f" > "$f.tmp" && mv "$f.tmp" "$f"
    fi
done < <(find "$ROOT_DIR" -name "*.go" -not -path "$ROOT_DIR/.git/*" -print0 | sort -z)
