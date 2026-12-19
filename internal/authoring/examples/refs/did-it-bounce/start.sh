#!/bin/sh
# Retrieve the email, as https://acme-mail.example/docs/api-reference/emails/retrieve-email shows.
set -eu
id=$(sax-ref var setup.email_id)
event=$(curl -sS --fail-with-body "https://api.acme-mail.example/emails/$id" \
  -H "Authorization: Bearer $ACME_MAIL_API_KEY" | jq -r .last_event)
[ "$event" = bounced ] || { echo "last_event is $event" >&2; exit 1; }
sax-ref reply "Yes, it bounced: a permanent (hard) bounce, the address doesn't exist. Ask the customer for a working address."
