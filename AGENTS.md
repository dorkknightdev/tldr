# Agent guidelines

## Project

- A single Go binary that uses only the standard library. Don't add third-party
  dependencies without asking.
- The UI is `static/index.html`, which `page.go` embeds into the binary. Run
  `go run .` again to see changes.
- Settings come from `TLDR_*` environment variables (`TLDR_PORT`,
  `TLDR_DATA_DIR`). There is no config file. Document any new variable in
  `README.md`.

## Checking changes

- Run `gofmt -l .` (it should print nothing) and `go vet ./...`.
- There are no tests yet. To try a change, run the app against a throwaway data
  folder so your real `library.json` isn't touched:
  `TLDR_DATA_DIR=$(mktemp -d) go run .`

## Commits

- Use Conventional Commits: `feat:`, `fix:`, `docs:`, `refactor:`, `chore:`.
