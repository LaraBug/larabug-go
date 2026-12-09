# Contributing

Contributions are **welcome** and will be fully **credited**.

Please read and understand the contribution guide before creating an issue or pull request.

## Etiquette

This project is open source, and as such, the maintainers give their free time to build and maintain the source code
held within. They make the code freely available in the hope that it will be of use to other developers. It would be
extremely unfair for them to suffer abuse or anger for their hard work.

Please be considerate towards maintainers when raising issues or presenting pull requests. Let's show the
world that developers are civilized and selfless people.

It's the duty of the maintainer to ensure that all submissions to the project are of sufficient
quality to benefit the project. Many developers have different skillsets, strengths, and weaknesses. Respect the maintainer's decision, and do not be upset or abusive if your submission is not used.

## Viability

When requesting or submitting new features, first consider whether it might be useful to others. Open
source projects are used by many developers, who may have entirely different needs to your own. Think about
whether or not your feature is likely to be used by other users of the project.

## Procedure

Before filing an issue:

- Attempt to replicate the problem, to ensure that it wasn't a coincidental incident.
- Check to make sure your feature suggestion isn't already present within the project.
- Check the pull requests tab to ensure that the bug doesn't have a fix in progress.
- Check the pull requests tab to ensure that the feature isn't already in progress.

Before submitting a pull request:

- Check the codebase to ensure that your feature doesn't already exist.
- Check the pull requests to ensure that another person hasn't already submitted the feature or fix.

## Requirements

If the project maintainer has any additional requirements, you will find them listed here.

- **Format and vet.** `gofmt -l .` prints nothing, and `go vet ./...` passes, in the repository and in each adapter's directory.

- **Add tests!** Your patch won't be accepted if it doesn't have tests. `go test -race ./...` runs them, in the repository and in each adapter's directory. Tests never send anything to www.larabug.com: they post to a local test server.

- **Keep the core free of dependencies.** The module at the root imports the standard library only. Support for a library goes in an adapter, a module of its own in a directory of its own, with a `replace` of the core to `../`.

- **Document any change in behaviour.** Make sure the `README.md`, the pages in `docs/`, `docs/API.md` and the API documentation are kept up to date.

- **Consider our release cycle.** We try to follow [SemVer v2.0.0](https://semver.org/). Randomly breaking public APIs is not an option.

- **Keep the minimum Go version.** The core builds and tests on Go 1.25, the `go` line in `go.mod`, and the workflow checks it. Go supports its two latest releases, 1.26 and 1.27 today; 1.25 keeps one release of room for applications that upgrade a step behind, while every release still supported gets security fixes for the `net/http` the SDK hooks into. The libraries the adapters are for set the same floor or a higher one (gin 1.12 and echo v5 need Go 1.25, river needs 1.26), so a lower minimum in the core would buy little. An adapter may need a newer Go when its library does, and says so in its own `go.mod`.

- **One pull request per feature.** If you want to do more than one thing, send multiple pull requests.

- **Send coherent history.** Make sure each individual commit in your pull request is meaningful. If you had to make multiple intermediate commits while developing, please [squash them](https://www.git-scm.com/book/en/v2/Git-Tools-Rewriting-History#Changing-Multiple-Commit-Messages) before submitting.

## Security

Please do not report a security problem in a public issue. See [SECURITY.md](SECURITY.md).

**Happy coding**!
