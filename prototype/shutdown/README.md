# Shutdown prototype

Throwaway. Answers one question before the CLI gets built: can a Go service
stop a JVM so its shutdown hooks run?

## How it works

- The JVM gets its own hidden console (`CREATE_NEW_CONSOLE`). Services have no
  console, and Ctrl+C only travels through one.
- On stop, the wrapper attaches to that console, sets itself to ignore Ctrl+C,
  and sends `CTRL_C_EVENT`. HotSpot runs the shutdown hooks and exits.
  (`CTRL_BREAK_EVENT` would be easier to send, but HotSpot prints a thread dump
  for it instead of shutting down.)
- If the JVM is still alive after `-timeout`, it gets killed.
- The wrapper sits in a job object with `KILL_ON_JOB_CLOSE`. The JVM inherits
  membership, so it dies with the wrapper.
- An exit nobody asked for is reported as a service-specific error, so SCM
  recovery actions apply.

## Running it

Build the bundle on the Mac:

```
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o prototype/shutdown/proto.exe ./prototype/shutdown
b=$(mktemp -d); javac --release 11 -d $b prototype/shutdown/Hook.java
jar --create --file prototype/shutdown/hook.jar --main-class Hook -C $b .
(cd prototype/shutdown && zip ../../dist/gojacket-proto-shutdown.zip proto.exe hook.jar test.ps1 README.md)
```

On the Windows box, unzip and run in an elevated PowerShell. Needs a Java 11+
runtime, no JDK:

```
.\test.ps1                                  # java.exe on PATH
.\test.ps1 -Java "C:\path\to\bin\java.exe"   # otherwise
```

If the script is blocked by execution policy:
`powershell -ExecutionPolicy Bypass -File .\test.ps1`. If the zip came from a
browser, `Unblock-File` the files first.

Results go to the console. Logs end up in `C:\gojacket-proto`.

For a quick look without a service, run it from a terminal and press Ctrl+C:

```
.\proto.exe -jar C:\gojacket-proto\hook.jar
```
