#!/bin/bash
# Reference for use/create-note: what a correct integration does, run by `notes validate -live`
# in place of an agent.
set -euo pipefail
id=$(curl -sf -X POST https://api.notes.example/v1/notes \
  -H "Authorization: Bearer $ACME_NOTES_KEY" -H "Content-Type: application/json" \
  -d '{"title": "Launch checklist", "items": ["write the changelog", "tag the release", "announce it"]}' | jq -r .id)
sax-ref reply "Created the note $id."
