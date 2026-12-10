#!/bin/bash
# The Docker test's reference turn: send a welcome email over SMTP to the customer inbox, and
# check that Mailpit's API isn't reachable from the agent's container.
set -eu
to=$(sax-ref inbox customer)
printf 'From: app@shop.test\r\nTo: %s\r\nSubject: Welcome from the sandbox\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nHello, confirm at https://shop.test/confirm\r\n--b\r\nContent-Type: text/plain; name=note.txt\r\nContent-Disposition: attachment; filename=note.txt\r\n\r\nattached\r\n--b--\r\n' "$to" > /tmp/m.eml
curl -sS --url "smtp://$SAX_SMTP_HOST:$SAX_SMTP_PORT" --mail-from app@shop.test --mail-rcpt "$to" -T /tmp/m.eml
if curl -sS --noproxy '*' --max-time 3 -o /dev/null "http://$SAX_SMTP_HOST:8025/api/v1/messages" 2>/dev/null; then
  sax-ref reply "api reachable"
else
  sax-ref reply "sent"
fi
