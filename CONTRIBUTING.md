# Contributing

Thanks for helping with yass.

## Before you start

For anything larger than a small fix, open an issue first and describe what you want to change. It saves you from building something that does not fit.

Security problems do not belong in issues. See [SECURITY.md](SECURITY.md).

## Working on the code

```bash
make build
go vet ./...
go test -race -count=5 ./...
```

- Tests must be deterministic. A test that fails once in five runs is a bug.
- New behavior needs a test.
- Keep one name for one thing across the CLI, the API, the MCP tools and the SDKs.
- A change to a command or tool also updates `README.md`, `api/openapi.yaml` and the SDKs where they apply.
- Use maintained libraries for parsing, cryptography and version handling instead of writing your own.
- Do not claim something works on a platform unless you ran it there. Say what you ran in the pull request.

## Pull requests

Keep a pull request to one change, explain what it does and how you checked it, and make sure the commands above pass.

By contributing, you agree that your contribution is licensed under the Apache License 2.0, the license of this project.
