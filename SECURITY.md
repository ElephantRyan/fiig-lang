# Security

## Reporting a vulnerability

Report it privately: on GitHub, open the repository's **Security** tab and
choose **Report a vulnerability**. Please don't open a public issue.

Say what is affected (the toolchain, a standard library package, a bundled
driver, or the container image), which release, and how to reproduce it.
You'll get an answer within a week. A fix ships in the next release, or in
a patch release when the issue is serious, and the release notes credit
you unless you'd rather they didn't.

## What is supported

fiig is alpha. Only the latest release gets fixes; upgrade to it rather
than expecting a fix to an older one.

## What counts

- The checker accepting a program it should refuse, when that lets code
  reach something its declared capabilities don't allow.
- A `Secret` that can be shown: logged, returned, or compared in a way that
  leaks it through timing.
- The runtime, `fiig serve`, or a standard library or bundled package
  mishandling input from the network: a crash, a hang, unbounded memory,
  or a request reading another's data.
- Anything in the release archives, the install scripts or the container
  image that isn't what the release built.

Known limits are listed in
[docs/known-limitations.md](docs/known-limitations.md); a report that one
of them is exploitable in a way the page doesn't say is still welcome.
