#!/usr/bin/env bash
# Load demo records into the curation store so the review app has something to show.
#
#   make seed                 # into projects/$FT_PROJECT (default order-management) in a workspace,
#                             # else data/curation.db (refuses if it already has records)
#   RESET=1 make seed         # back up the current store to data/backups/ first, then reseed
#   FT_STORE=/tmp/x.db make seed
#
# Everything runs offline with the dry-run model (--fake): no API keys, no cost.
# Records come from data/examples/ and end up in every state: queued for review, flagged
# drafts (refusal, too short, card number, near-duplicate, test-set overlap), a few approved
# and rejected, plus pending agent proposals and one agent batch.
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT="$PWD"
[ -x bin/ft ] || go build -o bin/ft ./cmd/ft

# In a workspace (ft-workspace.yaml), seed a project: FT_PROJECT, default order-management,
# created from the order-management template if it doesn't exist yet.
if [ -f ft-workspace.yaml ]; then
  PROJECT="${FT_PROJECT:-order-management}"
  [ -d "projects/$PROJECT" ] || bin/ft project new "$PROJECT" --template order-management
  cd "projects/$PROJECT"
  export FT_PROJECT="$PROJECT"
fi

STORE="${FT_STORE:-data/curation.db}"
export FT_REVIEWER="${FT_REVIEWER:-demo-reviewer}"
FT=("$ROOT/bin/ft" --store "$STORE")
EX=data/examples

count() { [ -f "$STORE" ] && sqlite3 "$STORE" "SELECT COUNT(*) FROM records" 2>/dev/null || echo 0; }
if [ "$(count)" != "0" ]; then
  if [ "${RESET:-}" != "1" ]; then
    echo "$STORE already has $(count) records. Run with RESET=1 to back it up and reseed." >&2
    exit 1
  fi
  mkdir -p data/backups
  backup="data/backups/$(basename "$STORE" .db)-$(date +%Y%m%d-%H%M%S).db"
  "${FT[@]}" data backup "$backup" >/dev/null 2>&1 || cp "$STORE" "$backup"
  rm -f "$STORE" "$STORE-wal" "$STORE-shm"
  echo "backed up the old store to $backup"
fi

step() { printf '\n\033[1m== %s\033[0m\n' "$*"; }

# id_for TEXT: id of the record whose current messages contain TEXT.
id_for() {
  local q=${1//\'/\'\'}
  sqlite3 "$STORE" "SELECT r.id FROM records r JOIN revisions v ON v.id = r.current_rev
                    WHERE v.messages LIKE '%$q%' ORDER BY r.created_at LIMIT 1"
}

step "Import hand-written records"
"${FT[@]}" source import "$EX/demo/support.jsonl" --category-field category
"${FT[@]}" source import "$EX/faq.csv" --user-field question --assistant-field answer --category-field topic || true
"${FT[@]}" source import "$EX/transcripts.txt" --category shipping

step "Generate Q&A from the refund policy (dry-run model)"
"${FT[@]}" source generate docs "$EX/refund-policy.md" --category returns --per-passage 3 --fake --yes

step "Quality pass: dedup, rules, decontamination, judge"
"${FT[@]}" quality run --fake --yes

step "Some review decisions"
# "How do I reset my password?" stays a flagged draft on purpose: its answer has a support
# email address, which the PII rule flags. A reviewer overrides that flag to approve it.
approve=(
  "Can I change the email on my account?"
  "Do you ship to Canada?"
  "Why was I charged twice?"
  "Can I cancel my order?"
  "Can I exchange shoes for a different size?"
  "How do I delete my account?"
)
for q in "${approve[@]}"; do
  id=$(id_for "$q"); [ -n "$id" ] && "${FT[@]}" review approve "$id" || echo "  (not approved: $q)"
done
id=$(id_for "Can two people share one account?")
[ -n "$id" ] && "${FT[@]}" review reject "$id" --reason "Off-policy: we don't advise on account sharing" || true

step "Agent proposals waiting for a reviewer"
id=$(id_for "Why hasn't my tracking updated")
[ -n "$id" ] && "${FT[@]}" agent propose "$id" "Mention that international orders can take up to 10 business days" --fake --yes || true
id=$(id_for "Do I have to pay for return shipping?")
[ -n "$id" ] && "${FT[@]}" agent propose "$id" "Make the answer friendlier and shorter" --fake --yes || true
"${FT[@]}" agent bulk start --category billing --instruction "End every answer by offering further help" --preview 3 --fake --yes || true

step "Done"
sqlite3 -column -header "$STORE" "SELECT state, COUNT(*) AS records FROM records GROUP BY state ORDER BY 2 DESC"
echo
echo "Open the review app:  FT_REVIEWER=\$USER bin/ft review serve   (http://127.0.0.1:8377)"
