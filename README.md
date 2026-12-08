# gojacket

Run a JAR as a Windows service. One executable, one JAR, nothing else.

```
C:\Services\MyApp\
├── gojacket.exe
└── myapp.jar
```

## Invariant

**The wrapper owns the process. The application owns its configuration.**

gojacket manages the lifecycle of a JVM process through the Windows Service
Control Manager (SCM). It knows nothing about the application inside the JAR:
no logging frameworks, no profiles, no property files, no app-specific
environment variables.

## Usage

```
gojacket install   --name MyApp --jar myapp.jar [options] [-- app args...]
gojacket start     MyApp
gojacket stop      MyApp
gojacket restart   MyApp
gojacket status    MyApp
gojacket uninstall MyApp
gojacket version
```

Run these from an elevated prompt.

`install` options:

| Flag                 | Meaning                                                              |
| -------------------- | -------------------------------------------------------------------- |
| `--name`             | Service name (required).                                             |
| `--jar`              | JAR to run (required). Made absolute, must exist.                    |
| `--display-name`     | Name shown in the Services console. Default: the service name.       |
| `--description`      | Description shown in the Services console.                           |
| `--java`             | Path to `java.exe`. Default: `%JAVA_HOME%\bin\java.exe`, then `PATH`. |
| `--jvm-opt`          | JVM option, e.g. `--jvm-opt -Xmx512m`. Repeatable.                   |
| `--workdir`          | Working directory. Default: the JAR's directory.                     |
| `--stop-timeout`     | How long the JVM gets to shut down before it is killed. Default `30s`. |
| `--startup-window`   | How long JVM console output is logged after start. Default `2m`, `0` = not at all. |
| `--start`            | `auto` (default), `delayed` or `manual`.                             |
| `-- app args...`     | Everything after `--` is passed to the application unchanged.        |

The JVM is started as `java [jvm opts] -jar <jar> [app args]`. The Java path is
resolved once, at install time, and stored as an absolute path.

Launch parameters are stored in the service registration itself (the service's
binary path, which is `gojacket.exe run ...`). There is no configuration file.
`status` reads them back, including the startup window (`startup log:`). `gojacket run` with the same flags starts the JVM in
the foreground, which is handy for debugging; Ctrl+C stops it.

## Where things go

- **Windows Event Log**, Application log, source = the service name:
  wrapper messages only (JVM started, exit code, stop requested, kill after
  timeout, startup failures). The source is registered by `install` and removed
  by `uninstall`. An existing source with the same name that belongs to
  something else is left alone (`install` warns).
- **`<workdir>\<name>.out.log`**: the JVM's console output, but only around
  the edges. Applications log to their own files, so while the app runs
  normally nothing is written here.
  - Startup: output is written for `--startup-window` after each start
    (default 2 minutes, `0` = none), then a marker says it stopped.
    This is where bootstrap errors show up before the application's own
    logging is configured.
  - Running: the last 64 KB are kept in memory only.
  - Stop requested: a marker, then all output until the JVM exits.
  - Unexpected exit: the in-memory tail is written out first.
  - Every exit, requested or not, ends with `--- gojacket: JVM exited, exit code N ---`.
    A JVM that fails to start gets the same line with the error instead.

  Each start appends a `--- gojacket: JVM starting <time> ---` line, so a crash
  loop keeps its history. The file is capped: when it passes 10 MB it is rolled
  to `<name>.out.log.1`, replacing the previous backup.

## Failure handling

`install` sets SCM recovery to restart the service 10 seconds after each of the
first three failures, with the failure count reset after one day. Recovery also
applies to non-crash failures, because the wrapper reports an unexpected JVM
exit (even with exit code 0) as a service-specific error. After the third
failure the service stays down until it is started again. Change this with `sc.exe failure` if you want
different behavior.

The preshutdown timeout is set to the stop timeout plus 10 seconds, so a
machine shutdown waits for the JVM's shutdown hooks.

## Updating a JAR

No reinstall needed. The registration points at the path, not the contents:

```
gojacket stop MyApp
copy /y new-myapp.jar C:\Services\MyApp\myapp.jar
gojacket start MyApp
```

Reinstall (`uninstall`, then `install`) only to change launch parameters or to
point the service at a different `gojacket.exe`.

### Upgrading gojacket.exe

Replace the file the services point at (stop the services first, Windows locks
a running `.exe`). Two things to know:

- Services registered before `--startup-window` existed get the 2 minute
  default when the new `gojacket.exe` reads their registration. Their
  steady-state console output is no longer written to `<name>.out.log`.
  Reinstall with `--startup-window 0` if you want no startup capture either.
- An older `gojacket.exe` can't parse a registration that contains
  `--startup-window`, so don't swap an old binary back in. Reinstall with the
  old one instead.

## Design

| Package                                   | Responsibility             |
| ----------------------------------------- | -------------------------- |
| `os/exec`                                 | JVM process execution      |
| `golang.org/x/sys/windows/svc`            | Service lifecycle          |
| `golang.org/x/sys/windows/svc/mgr`        | Registration and management|
| `golang.org/x/sys/windows/svc/eventlog`   | Wrapper diagnostics        |

Things that matter:

- **Graceful shutdown.** Don't kill the JVM. Shutdown hooks must run.
- **Process ownership.** The JVM runs inside a Job Object so it can't be orphaned.
- **Crash propagation.** Unexpected JVM exit is reported as a service failure;
  Windows recovery actions handle restarts.
- **Working directory.** Set explicitly to the JAR's directory, never System32.
- **Bootstrap diagnostics.** Errors before the application's logging is up are
  captured in a size-capped `<name>.out.log` without interfering with
  application logging.

## Non-goals

- No embedded watchdog. Use SCM recovery.
- No logging framework. Wrapper diagnostics go to the Windows Event Log.
- No YAML/JSON/TOML configuration.
- No knowledge of any particular Java framework.

## Installation

Two supported layouts. `install` stores the absolute path of the `gojacket.exe`
it was run from, so either works.

- **Next to the JAR.** Ship `gojacket.exe` with the app. No machine
  prerequisites, wrapper version pinned per app.
- **Machine-wide.** One copy in `C:\Program Files\gojacket\`, shared by all
  services, on the system `PATH`.

### Installer

From an elevated PowerShell (5.1 or 7):

```
irm https://raw.githubusercontent.com/fiscma/gojacket/main/install.ps1 | iex
```

It installs the latest release (amd64 or arm64), verifies the SHA-256 against
`checksums.txt`, and adds the install directory to the machine `PATH`.

To pin a version or change the directory, set environment variables first:

```
$env:GOJACKET_VERSION = "v0.1.0"
$env:GOJACKET_INSTALL_DIR = "D:\Tools\gojacket"
irm https://raw.githubusercontent.com/fiscma/gojacket/main/install.ps1 | iex
```

or download the script and pass parameters:

```
.\install.ps1 -Version v0.1.0 -InstallDir D:\Tools\gojacket
```

If `gojacket.exe` is already installed and in use, the installer renames it to
`gojacket.old.exe` and installs the new one next to it. Running services keep
the old version until they are restarted. Leftover `.old` files are removed on
the next run. A custom install directory must not be writable by non-admins;
the installer warns but does not touch its permissions.

### Manual download

Download `gojacket_<version>_windows_<amd64|arm64>.zip` and `checksums.txt` from
[Releases](https://github.com/fiscma/gojacket/releases). Compare the hash,
then unzip:

```
(Get-FileHash .\gojacket_0.1.0_windows_amd64.zip -Algorithm SHA256).Hash
Select-String gojacket_0.1.0_windows_amd64.zip checksums.txt
```

Services usually run as LocalSystem. Keep `gojacket.exe` somewhere only
administrators can write.

## Building

Windows only:

```
GOOS=windows GOARCH=amd64 go build -o gojacket.exe -ldflags "-X main.version=1.0.0" ./cmd/gojacket
```

## Testing

Unit tests run anywhere (`go test ./...`). The service behavior needs a real
Windows machine:

```
scripts/bundle.sh        # writes dist/gojacket-test-bundle.zip
```

Unzip it on Windows (a Java 11+ runtime is enough) and run `test.ps1` in an
elevated PowerShell. It installs a test service through the CLI and checks
graceful stop, restart, crash recovery, orphan prevention, `status` and
`uninstall`. Pass `-Java C:\path\to\java.exe` if java is not on `PATH`.

CI runs the same script on GitHub's hosted Windows runners, together with the
Go tests natively on Windows.

## Releasing

Tag and push:

```
git tag v0.1.0
git push origin v0.1.0
```

The release workflow runs the tests, then GoReleaser builds the Windows zips
(amd64, arm64), `checksums.txt` and the GitHub release. Tags with a suffix
such as `v0.2.0-rc.1` are marked as prereleases, and the installer ignores them
unless asked for that version.

## License

[0BSD](LICENSE). Do whatever you want.
