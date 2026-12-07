const { readFileSync } = require('node:fs');
const { chromium } = require('playwright');

async function verifyPlayback() {
  const ids = readFileSync(process.env.TEST_IMMICH_LIVE_STILLS, 'utf8').trim().split('\n');
  const browser = await chromium.launch();
  try {
    const context = await browser.newContext({ baseURL: process.env.TEST_IMMICH_URL, locale: 'en-US' });
    await context.request.post('/api/auth/login', {
      failOnStatusCode: true,
      data: { email: 'acceptance@example.org', password: process.env.TEST_IMMICH_PASSWORD },
    });
    const onboarded = { data: { isOnboarded: true }, failOnStatusCode: true };
    await context.request.post('/api/system-metadata/admin-onboarding', onboarded);
    await context.request.put('/api/users/me/onboarding', onboarded);
    const page = await context.newPage();

    for (const id of ids) {
      await page.goto('/photos/' + encodeURIComponent(id));
      await page.getByRole('button', { name: 'Play Motion Photo', exact: true }).click({ timeout: 60_000 });
      await page.locator('video').waitFor({ state: 'visible' });
      await page.waitForFunction(() => {
        const video = document.querySelector('video');
        return video?.videoWidth > 0 && video.currentTime > 0 &&
          video.getVideoPlaybackQuality().totalVideoFrames > 1;
      }, undefined, { timeout: 60_000 });
    }
    console.log(`Verified ${ids.length} imported Live Photo(s) displayed and played decoded frames in Immich.`);
  } finally {
    await browser.close();
  }
}

verifyPlayback().catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});
