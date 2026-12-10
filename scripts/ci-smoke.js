'use strict';
// Runs the shared page check (/tmp/smoke.js, written by ci-templates'
// .smoke-test) and then a vault-specific one, with a stand-in signer.
//
// Stand-in signer: on load the page asks the signer whether the visitor is
// already signed in. CI must not ask the production signer, and an unreachable
// one logs console errors, which fail the shared check. This one answers 200
// with no user, which the page reads as "not signed in".
//
// Sign-in form check: the shared check accepts any element with more than 50
// characters of markup and falls back to <body>. Vault's index.html has that
// much before any script runs, so a page that renders nothing and logs nothing
// would pass it.
const http = require('http');
const { spawn } = require('child_process');
const { chromium } = require('playwright');

const SMOKE_URL = process.env.SMOKE_URL;
const TIMEOUT = parseInt(process.env.SMOKE_TIMEOUT || '30000', 10);
const SIGNER_PORT = 7777;

const signer = http.createServer((req, res) => {
  res.setHeader('Access-Control-Allow-Origin', req.headers.origin || '*');
  res.setHeader('Access-Control-Allow-Credentials', 'true');
  res.setHeader('Access-Control-Allow-Headers', req.headers['access-control-request-headers'] || '*');
  res.setHeader('Access-Control-Allow-Private-Network', 'true');
  res.setHeader('Content-Type', 'application/json');
  console.log(`[signer] ${req.method} ${req.url}`);
  res.end('{}');
});

const sharedCheck = () =>
  new Promise((resolve, reject) => {
    const child = spawn(process.execPath, ['/tmp/smoke.js'], { stdio: 'inherit' });
    child.on('error', reject);
    child.on('exit', (code) => resolve(code === 0));
  });

async function signInFormCheck() {
  const browser = await chromium.launch({
    args: ['--no-sandbox', '--unsafely-treat-insecure-origin-as-secure=' + SMOKE_URL],
  });
  try {
    const page = await browser.newPage();
    await page.goto(SMOKE_URL, { timeout: TIMEOUT });
    await page.getByRole('heading', { name: 'Welcome to Cloistr Vault' }).waitFor({ timeout: TIMEOUT });
    await page.locator('#root input[type="email"]').first().waitFor({ timeout: TIMEOUT });
    console.log('[smoke] PASS: sign-in form is on the page');
    return true;
  } catch (err) {
    console.error('[smoke] FAIL: the sign-in form never appeared: ' + err.message);
    return false;
  } finally {
    await browser.close();
  }
}

(async () => {
  await new Promise((resolve, reject) => {
    signer.on('error', reject);
    signer.listen(SIGNER_PORT, resolve);
  });
  // Run both even if the first fails: the console errors say why, the form
  // check says whether a visitor would notice.
  const shared = await sharedCheck();
  const form = await signInFormCheck();
  process.exit(shared && form ? 0 : 1);
})().catch((err) => {
  console.error('[smoke] FAIL: ' + err.stack);
  process.exit(1);
});
