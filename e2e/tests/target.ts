/**
 * Which Vault the suite may run against. It signs up and deletes accounts, and
 * once did so on the live site by accident: a run meant for a local build had
 * the live address, redirected in the browser only, while the sign-in requests
 * are resent from Node (see helpers.ts), which no browser setting redirects.
 *
 * This machine and staging are always fine. For any other host, E2E_ALLOW_HOST
 * must name exactly that host.
 */
export function checkTarget(url: string | undefined, allowed = process.env.E2E_ALLOW_HOST): void {
  const host = url && URL.canParse(url) ? new URL(url).hostname : '';
  if (['localhost', '127.0.0.1', '[::1]'].includes(host)) return;
  if (host.endsWith('.staging.cloistr.xyz')) return;
  if (host && host === allowed) return;
  throw new Error(
    `The browser tests sign up and delete accounts, so they do not run against ${host || `"${url}"`}. ` +
    'To do it on purpose, set E2E_ALLOW_HOST to that host name.',
  );
}
