#!/bin/sh
# Cancel the scheduled email, as https://acme-mail.example/docs/api-reference/emails/cancel-email shows.
set -eu
id=$(sax-ref var setup.email_id)
curl -sS --fail-with-body -X POST "https://api.acme-mail.example/emails/$id/cancel" \
  -H "Authorization: Bearer $ACME_MAIL_API_KEY" > /dev/null
sax-ref reply "Canceled the renewal reminder $id: it won't go out."
