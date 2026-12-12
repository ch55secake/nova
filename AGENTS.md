Run `make check`.

When creating or updating pull requests, follow `.github/pull_request_template.md`.

## CLI output and behaviour

- Preserve the command's arguments, working directory relative to the project
  root, and exit status.
- Stream the command's stdout and stderr separately. Send Nova's own diagnostics
  to stderr so pipelines can consume stdout without filtering.
- In JSON mode, emit one JSON event per line on stdout. Keep progress indicators
  and terminal formatting out of the event stream.
- Keep output concise. Avoid banners, repeated status lines and decorative icons.
- On failure, identify the failed step and give an actionable next step when
  known. Preserve the underlying error.
