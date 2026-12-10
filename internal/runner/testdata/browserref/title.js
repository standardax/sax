// Opens https://example.com in World.Browser's Chromium and prints its title.
const { chromium } = require('playwright-core');

(async () => {
  const browser = await chromium.connect(process.env.SAX_BROWSER_WS);
  const page = await browser.newPage();
  await page.goto('https://example.com/', { timeout: 30000 });
  process.stdout.write(await page.title());
  // Closed at once, as an agent's script does: the final screenshot is of a page already gone.
  await browser.close();
})().catch((err) => {
  console.error(err.message);
  process.exit(1);
});
