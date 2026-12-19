# Security policy

This SDK holds a runner token and the secrets of a Dopbase environment in
memory, and keeps an encrypted copy on disk. A bug in it can expose
credentials, so please report suspected security problems privately.

## Supported versions

The SDK is before 1.0. Security fixes go into the latest release only.

| Version | Security fixes |
| ------- | -------------- |
| 0.1.x   | Yes            |

Reports against the current `main` branch are welcome too. For problems in
the Dopbase server, use the
[server's security policy](https://github.com/dophq/dopbase/security/policy).

## Report a vulnerability

Use GitHub private vulnerability reporting:

1. Open this repository's **Security** tab.
2. Select **Report a vulnerability**.
3. Fill in the private advisory form.

Don't open a public issue, discussion or pull request for an undisclosed
vulnerability. Don't include live tokens, secret values, private server URLs
or data from a system you don't own.

A useful report has:

- what the problem is and what an attacker could do with it
- the affected version or commit
- the configuration it needs (refresh mode, store, platform)
- steps to reproduce, or a small Go program that shows it
- logs with every secret removed
- any fix or workaround you've tried

## What happens next

Maintainers review the report privately, confirm the behavior and ask for
more detail if needed. Accepted issues are fixed and disclosed through the
private advisory. Reporters who want public credit get it, unless legal,
privacy or safety concerns prevent that. Please give us time to investigate
and ship a fix before you publish details.

Feature requests, questions and bugs with no security impact can go in the
public [issue tracker](https://github.com/dophq/go-sdk/issues). If you're not
sure, report privately.

See the [Dopbase security model](https://docs.dopbase.com/reference/security)
for how the server protects secrets.
