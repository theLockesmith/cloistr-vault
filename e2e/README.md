# Vault browser tests (vault-core R48)

Walks Vault in a real browser against a running copy. Every test makes its
own throwaway account and deletes it through Settings at the end.

```bash
cd e2e
npm ci
npx playwright install chromium
VAULT_URL=http://localhost:7710 npx playwright test   # docker-compose stack
```

The manual CI job `test:e2e` walks staging. To walk the live Vault, start the
job with the variables `VAULT_URL=https://vault.cloistr.xyz` and
`E2E_ALLOW_HOST=vault.cloistr.xyz`. Without the second the suite refuses any
host but this machine and staging, because it signs up and deletes accounts.

Redirecting the live address to a local build in the browser (for example
Chromium's `--host-resolver-rules`) does not keep a run local: the helpers
resend the sign-in requests from Node, which goes to the real host.

Runs at 1400 px and 390 px wide. One worker: the sign-in endpoints allow 30
requests a minute per address.

A requirement whose fix is not deployed yet is a `test.fixme` naming it.
Turn it into a test when the fix ships.
