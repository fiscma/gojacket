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
gojacket install   --name MyApp --jar myapp.jar
gojacket start     MyApp
gojacket stop      MyApp
gojacket restart   MyApp
gojacket status    MyApp
gojacket uninstall MyApp
```

Launch parameters are stored in the service registration itself. There is no
configuration file.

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
  captured without interfering with application logging.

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
  services. Planned: GitHub releases, a PowerShell installer
  (`irm .../install.ps1 | iex`), later winget.

Services usually run as LocalSystem. Keep `gojacket.exe` somewhere only
administrators can write.

## Building

Windows only:

```
GOOS=windows GOARCH=amd64 go build -o gojacket.exe ./cmd/gojacket
```

## License

[0BSD](LICENSE). Do whatever you want.
