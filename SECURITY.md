# Security Policy

## Supported versions

Security fixes go into the latest release only.

| Version | Supported |
|---------|-----------|
| 2.x     | Yes       |
| < 2.0   | No        |

## Reporting a vulnerability

Please **don't open a public issue** for security problems. Instead, either:

- use GitHub's private reporting: **[Report a vulnerability](https://github.com/ccchimi/storefront-api/security/advisories/new)** (preferred, the report stays private and we can work on the fix together), or
- email **xchimicasla@hotmail.com**.

Either way, include:

- what the problem is and what an attacker could do with it,
- the steps or requests to reproduce it (`curl` commands are ideal),
- the version (`storefront version`) or commit you tested.

This is a personal project maintained in spare time, so expect a first reply within a week. Once the issue is confirmed, I'll work on a fix, publish a release and credit you in the changelog, unless you'd rather stay anonymous. Please give me a reasonable chance to ship the fix before disclosing anything publicly.

## Scope

In scope: anything in this repository's code, such as sessions, access to another account's data, actions outside a role, SQL injection, or ways to break the numbers (shipping without charging, overselling, going around the credit check).

Not vulnerabilities:

- **The demo users and their shared password.** They only exist after running `storefront seed`.
- **The passwords in `docker-compose.yml`.** That file is for development.
- **Running without TLS.** The server expects a reverse proxy in front of it.
- **Locking someone out by failing their login on purpose.** Attempts are limited per email; see the README.

## Security measures in place

- Passwords are hashed with PBKDF2-SHA256 (600,000 iterations, a salt per user) and compared in constant time.
- Only the SHA-256 of a session token is stored. Sessions last 12 hours.
- Login attempts are counted before the password is checked, so parallel guesses can't get around the limit. An unknown email takes as long to answer as a wrong password.
- Another account's orders and statements answer `404`, the same as if they didn't exist.
- All SQL uses bound parameters. Bodies are limited to 256 KB and unknown fields are refused.
- Webhooks are signed with HMAC-SHA256 over the date and the body, and don't follow redirects.
- The image is static, distroless and runs as a non-root user.
- CodeQL runs on every push, Trivy scans the image, and Dependabot watches the dependencies.
