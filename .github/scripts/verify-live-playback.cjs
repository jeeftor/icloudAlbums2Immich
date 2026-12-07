const { readFileSync } = require('node:fs');
const { chromium } = require('playwright');

async function verifyPlayback() {
  const targets = readFileSync(process.env.TEST_IMMICH_PLAYBACK_TARGETS, 'utf8').trim().split('\n');
  const browser = await chromium.launch({ channel: process.env.TEST_IMMICH_BROWSER_CHANNEL });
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

    let livePhotos = 0;
    let videos = 0;
    for (const target of targets) {
      const [kind, id] = target.split(' ');
      if (kind === 'video') {
        await context.request.get('/api/assets/' + encodeURIComponent(id) + '/video/playback', {
          headers: { Range: 'bytes=0-0' },
          failOnStatusCode: true,
        });
        videos++;
        continue;
      }
      await page.goto('/photos/' + encodeURIComponent(id));
      await page.getByRole('button', { name: 'Play Motion Photo', exact: true }).click({ timeout: 60_000 });
      await page.locator('video').waitFor({ state: 'visible' });
      await page.waitForFunction(() => {
        const video = document.querySelector('video');
        return video?.videoWidth > 0 && video.currentTime > 0 &&
          video.getVideoPlaybackQuality().totalVideoFrames > 1;
      }, undefined, { timeout: 60_000 });
      livePhotos++;
    }
    console.log(`Verified ${livePhotos} imported Live Photo(s) displayed and played decoded frames in Immich.`);
    console.log(`Verified the playback endpoint for ${videos} standalone videos.`);
  } finally {
    await browser.close();
  }
}

verifyPlayback().catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});
