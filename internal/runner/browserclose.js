// sax's runner closes every page of World.Browser's sidecar once the agent's processes are
// stopped, before it reads the record (browser.go, closeBrowserPages): run as `node -` from
// /opt/browser (playwright-core), through the debugging port on 127.0.0.1, which sees every
// client's pages. A page the agent's script left would otherwise keep loading for the moments its
// client's goodbye is held back, and its requests land after the record was read.
// It prints how many pages it closed.
'use strict';

(async () => {
  const { chromium } = require('playwright-core');
  const b = await chromium.connectOverCDP('http://127.0.0.1:9222', { timeout: 15000 });
  let n = 0;
  for (const c of b.contexts()) {
    for (const p of c.pages()) {
      await p.close({ runBeforeUnload: false });
      n++;
    }
  }
  // Not b.close(): over CDP that would close the browser Grade's commands may still use.
  process.stdout.write(n + '\n', () => process.exit(0));
})().catch((err) => {
  process.stderr.write(String((err && err.message) || err).split('\n')[0] + '\n');
  process.exit(1);
});
