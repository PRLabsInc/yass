# Security

yass isolates untrusted code, so we treat security reports as the most important kind of report.

## Reporting a vulnerability

Please do not open a public issue for a vulnerability.

Report it privately through GitHub: open the repository's **Security** tab and choose **Report a vulnerability**. If you cannot use GitHub, use the contact form at [prlabs.si](https://prlabs.si/#contact) and say that it is a security report.

Include what you found, the yass version (`yass version`), the server's operating system and runtime (`yass status`), and steps to reproduce it. We will confirm that we received the report, tell you what we find, and credit you in the release notes if you want.

## What counts

- Code in a sandbox reaching another sandbox, the server, or the cloud metadata address.
- A model key or stored secret becoming readable from inside a sandbox.
- A sandbox started with `--network deny` reaching the internet.
- Access to the yass server without its token or SSH key.
- A download or update that installs something other than the published, checksummed release.

## Supported versions

Fixes go into the latest release. Update with `yass update` and `yass update --server`.
