---
title: "Decisions"
description: "Every architectural decision that has been locked, with the reasoning and the costs accepted."
---

# Jail Deck — Architecture Decisions

This document records architectural decisions that have been intentionally locked for the project.

Its purpose is to avoid repeatedly revisiting the same topics and to provide a stable foundation for future development. Each decision is identified by a unique ID.

---

## JD-001 — Runtime Privileges

**Status:** Locked

Jail Deck runs as **root** (in practice, launched via `doas jaildeck`).

### Rationale

Jail Deck is a system administration tool whose responsibilities require elevated privileges — jail lifecycle, ZFS dataset/snapshot management, and in-jail provisioning via `jexec` all need root. Running as root keeps the architecture simple and avoids a privileged-helper-process split.

---

## JD-002 — Binding Model

**Status:** Locked — revised 2026-09-04

The default bind address is:

```
127.0.0.1
```

Jail Deck manages jails on the host it runs on, not a fleet of machines — that is a scope statement, not an access restriction. The bind address is configurable via `JAILDECK_HOST`.

**The bind address is no longer a security control.** Authentication is unconditional (JD-003), so the default exists to reduce attack surface and to keep credentials off the wire by default — not to make anything safe. Binding elsewhere is an ordinary configuration choice.

A non-loopback bind sends the operator's password across the network, so such a deployment is expected to terminate TLS — a reverse proxy is the recommended path. Jail Deck warns at startup when bound non-loopback without TLS in front, but does not refuse: it cannot detect a proxy, and refusing would break the recommended deployment.

The previous wording — "operators may bind to another interface or `0.0.0.0` at their own risk" — is withdrawn. "At their own risk" is not a control, and the risk was mis-stated: Jail Deck runs as root (JD-001) and, from Phase 4 onward, can create and destroy jails and ZFS datasets. An unauthenticated reachable instance is not an information leak, it is unauthenticated root-equivalent control of the host.

### Rationale

An earlier revision of this decision made a non-loopback bind conditional on authentication being configured, enforced at startup. That interlock is withdrawn — not because it was wrong, but because it is unnecessary once authentication is unconditional. There is no longer a configuration in which the bind address determines whether the application is safe.

Defaulting to loopback still earns its place: it keeps the login form and session cookie off the network for the common single-host case, and it means the reverse-proxy deployment is the path of least resistance rather than an extra step.

What does not survive is the previous framing that local-only access "eliminates authentication concerns." It does not — see JD-003.

For reaching a localhost-bound instance from another machine without weakening the bind, see the operator guidance: an SSH `LocalForward` for ad-hoc access, or a reverse proxy terminating TLS for a permanent one.

**Amended 2026-10-21 — unix socket listener.** Jail Deck may also listen on a unix socket (`JAILDECK_SOCKET`), next to or instead of TCP. The socket is mode `0660` and owned by a configurable group, so a local automation client (JD-016) needs no TCP port and no TLS, and file permissions become a first access check. They are not the only one: the API token is still required on the socket, because JD-003's reasoning about who can reach loopback applies to anything in the socket's group.

**Amended 2026-10-22 — a browser cannot hold a session over plain HTTP.** "Expected to terminate TLS" above understates it for browser use. The session cookie is `Secure` (JD-003), so a browser discards it on any non-loopback plain-HTTP origin: `POST /api/auth/login` returns `200`, the cookie is dropped, and the next request returns `401` — which looks exactly like a rejected password, and is distinguishable from one only by the response body. TLS in front is therefore a **requirement** for the web interface on a non-loopback bind, not a recommendation. It is not a requirement for automation: `RequireAuth` checks the `Authorization: Bearer` token before any cookie, so an API client (JD-016) is unaffected. Browsers treat `localhost` as a secure context, which is why the default bind and the `LocalForward` above both work without TLS. The startup warning names this consequence as well as the plaintext password.

---

## JD-003 — Authentication

**Status:** Locked — amended 2026-10-01; revised 2026-09-04, supersedes the previous "no authentication" decision

The previous decision recorded its own trigger: *"revisit if remote/multi-user access becomes real."* Remote access became real — requiring an operator to set up an SSH tunnel before opening a web UI is poor ergonomics for a tool whose stated goal is to be the first thing opened after logging in. This decision is the revisit.

Jail Deck implements **mandatory single-operator authentication**. There is no unauthenticated mode, on any bind address, including loopback. There is no flag to disable it.

**Session model — opaque token in a cookie, not JWT.**

- On successful login the server issues a cryptographically random token and stores it server-side, keyed to an expiry.
- The token is delivered as a cookie with `HttpOnly`, `Secure`, `SameSite=Strict`, and an explicit `Path` and `MaxAge`.
- The frontend never reads, stores, or attaches the credential; the browser does. The SPA determines login state by calling an identity endpoint and branching on `200` vs `401`.
- Logout deletes the server-side entry, which revokes the session immediately.

**Credential storage:** a single operator password, stored as an **argon2id** hash in the application state file (JD-011). No user management, no roles, no registration — consistent with "complex user/team permissions" being out of scope.

**Credential bootstrapping — a CLI subcommand, not a first-run screen and not a printed token.**

```
jaildeck passwd                 # prompts on the tty, no echo
jaildeck passwd --stdin         # reads from stdin, for unattended installs
```

The subcommand is the only writer of the credential; it hashes with argon2id and writes the state file atomically with restrictive permissions. It requires root, consistent with JD-001. The credential is **not** also accepted from configuration or the environment: two sources for one credential produces a precedence question that will be answered wrongly at the worst moment.

**Starting without a credential is a fatal error**, naming the fix. Fail closed — consistent with there being no unauthenticated mode.

The resulting installation sequence:

```sh
pkg install jaildeck
jaildeck passwd
sysrc jaildeck_enable=YES
service jaildeck start
```

Changing the credential invalidates existing browser sessions, but **not** API tokens — see below.

**There is no password-recovery flow.** Root on the host runs `jaildeck passwd` again. This is not a gap: root can already do everything Jail Deck can do, so there is no privilege to protect behind a recovery mechanism and nothing to design.

**Optional API token:** a separate, long-lived token accepted in an `Authorization` header, for scripting the JSON API. This is a distinct credential from the browser session and is not a reason to change the session model.

Tokens are random, stored as a **fast** hash, and named. The hash is SHA-256, not argon2id: key stretching exists to compensate for the low entropy of a human password, and a 256-bit value from `crypto/rand` has nothing to buy back. Using argon2id here would cost 64 MiB and ~67 ms per request on an endpoint meant for scripting, and `Authorization` is unauthenticated until verified — so it would rebuild the amplification the login bound exists to contain. Each token carries an operator-chosen unique name, because "revocable" is meaningless if the operator cannot say *which* token to revoke six months later.

**Changing the operator password does not revoke API tokens.** This is deliberate, and it is the one place where tokens and sessions behave differently.

A session is bound to the credential it was issued against — it records a fingerprint of the stored hash, and `passwd` invalidates every live session by writing the file. A token is not: it is an independent credential, created and revoked on its own.

The reasoning is about who is affected. A session belongs to a human who is present and can log in again. A token belongs to an unattended script, and silently breaking every cron job because an operator rotated their own password is behaviour people work around badly — by never rotating, or by sharing the password instead of issuing tokens. The explicit answer for a compromise is `jaildeck token revoke`, which revokes exactly what was compromised and nothing else.

The cost is that a password rotation is not a blanket revocation. An operator who needs that must revoke the tokens as a separate, deliberate step.

**A token is root-equivalent** (amended 2026-10-21). Jail Deck runs as root (JD-001), and once jail creation, exec and storage writes exist, any token can create a jail with arbitrary contents, run a command in any jail, or destroy a dataset. A token should therefore be held only on the host it controls — by an automation client running there, reaching Jail Deck over the unix socket (JD-002) — and never copied to another machine. Named tokens are exactly what such a client needs, so no new credential type is introduced.

### Rationale

**Why authentication is unconditional, including on loopback.** An earlier revision made authentication optional for a loopback bind, on the reasoning that localhost is reachable only by the operator. That reasoning is wrong, and wrong in a way that matters specifically for this application:

- **A jail with `ip4=inherit` shares the host's network stack, including `127.0.0.1`.** A jail host is precisely the environment where loopback is not a private channel. A compromised jail could reach an unauthenticated Jail Deck and, through it, control every other jail and the host. The tool's own threat model contains the thing it manages.
- **Any unprivileged local user can connect to a loopback port.** With no authentication, that is a direct path from an ordinary shell account to root-equivalent control.
- **A web page the operator visits can issue cross-origin requests to `127.0.0.1`.** Same-site cookie policy and CORS mitigate much of this, but an endpoint requiring no credential at all has nothing to mitigate.

"Localhost only" was never an access control; it was an assumption about who is on the machine. For an application running as root with `zfs destroy` in reach, that assumption is not worth the convenience it buys.

Making authentication unconditional also removes a whole category of configuration state: there is no "is auth enabled" branch, no startup interlock, no combination of settings that is quietly unsafe.

**Why not JWT.** JWT solves problems Jail Deck does not have: stateless verification across independent services, cross-origin frontends, and third-party API consumers. Jail Deck is one binary serving both the SPA and the API from one origin (JD-009), for one operator, on one host.

What remains is JWT's costs. Revocation requires a server-side denylist, which discards the statelessness that was the only reason to choose it — and for a tool running as root with `zfs destroy` in reach, immediate revocation is the single most important security operation, not an afterthought. Browser storage is the other cost: `localStorage` is readable by any successful XSS, whereas an `HttpOnly` cookie is not; and storing a JWT in a cookie concedes the argument. Finally, JWT carries a class of implementation vulnerabilities — algorithm confusion, `alg: none`, expiry and refresh-token handling — that opaque tokens simply do not have.

A server-side session store for a single operator is one map behind a mutex. The "stateless scales better" argument has no force at n=1, and sessions not surviving a restart is acceptable — arguably desirable — for an administrative tool.

**Why not PAM.** Authenticating against the host's own users is the more FreeBSD-native option and was considered. It is rejected because Go PAM bindings require **cgo**, which forfeits the pure-Go property that lets a FreeBSD binary be cross-compiled from another platform in seconds. That build simplicity is worth more than avoiding one password hash, and a single-operator credential fits the scope better than host-user integration.

**Why a subcommand rather than a one-time token printed at startup.** The printed-token pattern (as used by Jupyter) depends on the program running in the foreground with an operator watching its output. Jail Deck is started by `rc.d` and daemonizes; its output goes to a log file or to `/dev/null`, and nobody is watching. The token would come to rest inside `/var/log`, where it is a live credential at rest in a file that may be world-readable, log-rotated, or shipped to a remote syslog — taking the credential off the machine entirely. The pattern is a poor fit for a service, as opposed to an interactive application.

A CLI subcommand is also the established convention for exactly this problem: `htpasswd` for Apache and nginx, `initdb` for PostgreSQL. Credentials are established out of band from the daemon's lifecycle, by an administrator who is present, rather than by the daemon at a moment when nobody is.

**CSRF.** `SameSite=Strict` addresses cross-site request forgery for the cookie path; the `Authorization` header path is immune by construction. This supersedes any earlier treatment of CSRF written against server-rendered HTML forms.

**TLS.** Authentication over plaintext on a LAN is weak. A non-loopback deployment is expected to terminate TLS — a reverse proxy is the recommended path, keeping certificate handling out of Jail Deck. `Secure` cookies remain valid over `http://localhost`, so the loopback development case needs no exception.

---

## JD-004 — Jail Discovery

**Status:** Locked

Jail Deck discovers jails through two sources, merged:

```
jls                                      # running jails, authoritative for status
/etc/jail.conf, /etc/jail.conf.d/*.conf  # configured jails, including stopped ones
```

A jail present in configuration but not in `jls` is shown as stopped; a jail present in `jls` but not found in configuration is still shown (with a warning logged). A missing `/etc/jail.conf` is treated as "zero jails configured there," not an error — jail definitions may live entirely under `jail.conf.d/` with no top-level file present.

### Rationale

An operator needs to see a stopped jail in order to start it, so configuration parsing is a read path even before config editing exists.

**Amended 2026-10-21.** A jail listing also returns the jail's child datasets and its ZFS user properties (`zfs get -H -r -o name,property,value,source -s local all <pool>`, filtered to names containing `:`). An automation client tags its jails with properties such as `otter:instance` and finds them again from the listing alone, with nothing stored in Jail Deck (JD-011).

---

## JD-005 — Jail Lifecycle Operations

**Status:** Locked

Starting, stopping, and restarting an existing jail uses FreeBSD's standard service interface:

```
service jail start <name>
service jail stop <name>
service jail restart <name>
```

### Rationale

`service` is the standard administrative interface FreeBSD operators already know. Building on it keeps behavior predictable instead of reimplementing jail lifecycle management at a lower level.

**Verified 2026-10-24** on 15.1-RELEASE-p5, against both questions this decision left open:

- `service jail start|stop <name>` drives a VNET stanza whose `exec.prestart` and `exec.poststop` create and destroy the epair, exactly as JD-017 assumed. The host end joins the bridge with the `private` flag set, the jail end is moved into the vnet, the jail's own `/etc/rc` configures it, and the stop takes both ends away again.
- Autostart reads `jail_list`, and a jail whose only configuration is `/etc/jail.conf.d/<name>.conf` starts from it. `service jail start <name>` works just as well for a name that is *not* in the list, so membership means "start at boot" and nothing more.

Neither answer changes this decision. What they did change is how much `service` can be trusted to *report*, which is JD-030.

---

## JD-006 — Storage Model

**Status:** Locked

Jail Deck requires **ZFS**. Jail root directories live inside ZFS datasets, and jail creation is built directly on ZFS primitives:

- a **release template** is a dataset holding a fetched, patched, updated FreeBSD userland, snapshotted once ready (`zfs snapshot pool/jails/templates/<release>@base`)
- a **new jail** is created by cloning that snapshot (`zfs clone pool/jails/templates/<release>@base pool/jails/containers/<name>`)

Support for UFS or plain-directory jail roots is out of scope.

### Rationale

ZFS clone-from-snapshot is what makes jail creation fast and cheap — copy-on-write, not a full userland copy per jail.

---

## JD-007 — Jail Creation via Template Cloning

**Status:** Locked

Creating a jail is a two-stage process:

1. **Release template preparation** (once per FreeBSD version): create a dataset, fetch `base.txz` for that release, extract it, patch in host `resolv.conf`/`localtime`, bring it to the current patch level with `freebsd-update`, snapshot it as `@base`. A template is only usable once its `@base` snapshot exists.

   *Built 2026-10-23, detached and polled per JD-008.* Four stages, each audited: `fetch-base`, `extract-base`, `update-template`, `create-snapshot`. **The snapshot is last, and that ordering is the point** — `base.txz` is the release as published, so a template sealed before `freebsd-update` would carry every advisory since into every jail cloned from it. A stage that fails leaves the template honestly not ready rather than sealed.

   `freebsd-update -b <root> --currently-running <release> --not-running-from-cron fetch install`, measured against the real tool on the deployment host: the **plain release** is what `--currently-running` wants, not a patch level, because a freshly unpacked `base.txz` is exactly the release as published — it answered "updating to 15.1-RELEASE-p6". `--not-running-from-cron` is what makes it non-interactive, and `fetch install` in one invocation exits 0 even when there is nothing new, which is the ordinary case for a recent release.
2. **Jail creation** (per jail, requires a ready template): clone the template snapshot into the jail's own dataset, generate the `jail.conf.d/<name>.conf` stanza, start the jail, and hand off to in-jail provisioning (`jexec` + `pkg`) for service-specific setup.

   *Built 2026-10-24 for `inherit`, `alias` and `disable` networking; the order and the failure path are JD-030.* The root is cloned into `<pool>/jails/containers/<name>` **in the template's own pool**, because a clone cannot cross one. The start is confirmed with `jls` rather than believed from an exit code. VNET (JD-017) and limits (JD-018) extend the same spec and are built too; child datasets and user properties are not.

### Rationale

Templates are shared, immutable-once-snapshotted bases; jails are cheap clones of them. This keeps jail creation fast and avoids re-fetching/re-patching a userland per jail.

**Amended 2026-10-21 — child datasets and root re-cloning.** A jail may have **child datasets** under its own dataset (e.g. `containers/<name>/data` mounted at `/var/db/postgres`), created with properties at creation time. Two reasons:

- **Quotas belong on a child.** A clone's `referenced` space includes the template's blocks, so a quota on the jail's root dataset counts the userland against the jail. A `refquota` on a child dataset counts only what the jail wrote.
- **State in a child makes the root replaceable.** A jail whose persistent state lives in a child can have its root re-cloned from a newer template snapshot — move the child aside with `zfs rename -u`, destroy and re-clone the root, move the child back. That is a generally useful upgrade path, not one specific to any consumer.

The same rename is what lets a jail be destroyed while its data is kept: `zfs destroy -r` on the jail takes its children and their snapshots with it, so anything worth keeping is renamed out first.

**Built 2026-10-24.** Child datasets and the jail's own user properties are part of the create: `datasets` and `properties` in the spec, made and set **after the root is cloned and before the stanza is written**, so a jail whose `/etc/rc` expects its data mounted finds it there and a quota is in force before the first write. Each child takes the native properties of JD-023's allowlist, and `mountpoint` is a path on the host — the one a child inherits is `<jail path>/<name>`, which is `/<name>` seen from inside the jail.

**A child mounted outside the jail is refused**, in the service rather than in the create, so the `PUT /api/jails/{name}/datasets/{child}` endpoint makes the same refusal. Measured on 15.1-RELEASE-p5: ZFS creates such a dataset without complaint, the jail cannot see it — and `zfs destroy -r` on the jail destroys it anyway, because it is the jail's child whatever it is mounted over. So destroying the jail would take a dataset living elsewhere on the host, and the operator would read its name in `taken` with no reason to look twice. Data meant to outlive the jail has its own door: `retain` moves it out of the jail's dataset tree, which is what makes the destroy leave it alone.

It is the one refusal in a create that cannot come before anything is created: the jail has no path until its root is cloned, and JD-021 fixes only where the layout is mounted, not that every pool mounts it alike. It is made at the datasets step, and a create stopped there has a cloned root and no stanza, which the response says (JD-030).

**What the idempotent `PUT` compares** (JD-016): a child the spec asks for and the jail does not have is a difference, and so is one the jail has that the spec does not name — a child takes space and goes with the jail, so it is part of the jail in a way a tag is not. Only direct children, because the spec describes one level and a deeper dataset is one it could neither ask for nor disown. Properties compare as a subset in both senses, which is what the write side already does: native properties are applied rather than replaced, and user properties are merged so that a tag another tool set survives (JD-023).

---

## JD-008 — Long-running Operations

**Status:** Locked — 2026-10-23 (scope narrowed 2026-09-04, amended 2026-10-21)

Fetching `base.txz`, extracting it and running `freebsd-update` take minutes. **The request that starts that work does not wait for it.** It returns `202` at once; the client watches the resource itself.

```
PUT /api/templates/15.1-RELEASE        -> 202, {"state": "fetching"}
GET /api/templates/15.1-RELEASE        -> {"state": "extracting",
                                           "running": {"step": "extract", "since": …}}
   …
GET /api/templates/15.1-RELEASE        -> {"state": "ready", "ready": true}
```

**There is no job, and no job id.** The thing being watched is the template, at the URL it will keep for the rest of its life. A handle that only exists while an operation is in flight would be a second identity for the same object, and a client that lost it would have no way back to the work it started.

### The state comes off the disk

`state` is read, not recorded. JD-011 already settled this when it listed "what state is a template in?" among the derived questions, and named the checks:

| State | What makes it true |
| --- | --- |
| `absent` | no dataset |
| `fetching` | nothing yet, and an operation is running |
| `fetched` | `media/<release>/base.txz` exists |
| `extracting` / `extracted` | the template's dataset exists and holds a userland |
| `updating` | as above, with an operation running |
| `ready` | the `@base` snapshot exists |

So a restart, a crash, or a client that never comes back cost nothing: the next `GET` reads the same filesystem and reports where the work actually got to. Nothing can disagree with the host, which is the whole of JD-011 in one sentence.

**It is also what makes the call retry-safe.** JD-016 wants an idempotent `PUT`; repeating this one resumes from whatever stage is already a fact on disk rather than starting again. That was the 2026-10-21 amendment's argument for staying synchronous, and it survives the move to `202` intact — because the idempotency never came from the response shape, it came from the stages being facts.

### `running` is in memory, and that is correct

One thing cannot be derived: whether a step is executing *right now*, as opposed to having stopped half way. A dataset that exists without `@base` looks identical whether `freebsd-update` is running in it or died an hour ago.

So the process keeps an in-memory record of what it is currently doing — step and start time — and reports it as `running` beside the derived state. It is deliberately **not persisted**:

- A restart kills the work, so a marker that survived the restart would be claiming something false. Losing it is the truthful outcome, not a limitation.
- Persisting it would make Jail Deck own durable state about operations, which is exactly the database JD-011 refuses. `/var/db/jaildeck/state.json` holds credentials because they cannot be re-derived; a step counter can be.

**What happened, as opposed to what is happening, is the audit log's job.** Every stage writes its own entry with the command, exit code and duration (JD-011), so a failed prepare is answered by the operations page rather than by a status field that would have to be invented and stored.

### Where the line is

| | |
| --- | --- |
| **Detached, `202`, polled** | preparing a release template; importing a VM image (JD-019) |
| **Synchronous** | everything else, including deriving a template with `pkg -c` |

The line is not "slow" in the abstract, it is **whether the operator needs to be told what is happening to keep using the tool**. Deriving a template with packages measured ~25 s on the deployment target — long enough to notice, short enough that a spinner is an honest answer. A 372 MB fetch followed by `freebsd-update` is not.

Deriving stays synchronous for a second reason: it shipped that way in v0.8.0, and a client that works should not be broken to make two endpoints in the same domain look alike.

### Why not the alternatives

**Synchronous with a long timeout** was the cheapest, and nearly won — JD-016's retry contract already covers the client that gives up. It loses on what the operator sees: minutes of spinner with no way to tell working from wedged, through an intermediary that may well cut the connection first. "Retry and find out" is an answer for a script, not for someone watching a release download.

**A task queue, or any job store**, is disproportionate at this scale and would reintroduce the database JD-011 removed. Two slow flows on one host do not need a scheduler.

**Server-Sent Events** streaming the command's own output is the nicest version of this and is not excluded — it sits on top of what is above rather than replacing it. It is not in the first implementation because the stream dies with a page reload while the polled state does not, an automation client has no use for it, and the command runner collects output rather than streaming it, so it is a change to the runner as much as to the API. Worth doing when watching `freebsd-update` scroll is worth that; the polled state is what makes the feature usable without it.

### Rationale

The decision that mattered was not the transport. It was refusing to invent a job object: once the resource is the thing you watch and its state is read off the disk, the asynchronous version of this API is barely different from the synchronous one, and nothing new has to be remembered, migrated or cleaned up.

---

## JD-009 — Frontend: Svelte SPA

**Status:** Locked

Jail Deck's UI is a **Svelte** single-page application. The backend exposes a JSON API; handlers do not render HTML fragments.

Production still ships as a single Go binary: the Svelte build output is embedded via `embed.FS`, the same way templates and static assets were previously. Node.js is a build-time dependency only, never a production one.

### Rationale

The growing feature set (templates, ZFS operations, jail creation flows) benefits from richer client-side interaction than server-rendered HTML fragment-swapping comfortably provides. Svelte was chosen over Vue after direct comparison. The migration happens early — while `jails` and the audit log are the only existing domains, there is a small, well-understood surface to convert. Every domain added afterward (storage, templates) is built API-first from the start, avoiding a larger migration later — see `docs/ROADMAP.md`. The JSON API landed first (Phase 1a); the Svelte UI was left to Phase 1b and shipped in v0.6.0, on the architecture JD-015 settles.

---

## JD-010 — Code Organization: Domain-Driven Packages

**Status:** Locked

Code is organized by **bounded context**, not by technical layer. Each domain package owns its entity/value-object types, its repository interface (port), its application use cases, and its HTTP handler — there is no separate presentation-layer package:

```
internal/
  jails/      # Jail entity, JailName value object, JailSystem port, JailService, JailHandler
  storage/    # Dataset/Snapshot/Template entities, port, service, handler
  audit/      # operation history log — shared infrastructure, not a domain
  common/     # AppError + HandlerError — shared HTTP error translation, used by every domain's handler
  system/
    command.go, exec_runner.go   # CommandRunner primitives
    freebsd/                      # adapter implementing jails.JailSystem
    fake/                          # in-memory adapter implementing jails.JailSystem, for non-FreeBSD dev
```

Domain package names are **plural** (`jails`, and `storage` etc. as they arrive). Repository ports are defined by the domain package that needs them (e.g. `jails.JailSystem` in `internal/jails/repository.go`) and speak in that domain's own types — not in a type owned by the infrastructure package that implements them. Adapters (`system/freebsd`, `system/fake`) depend on the domain package whose port they implement, never the reverse.

There is no separate `internal/handlers` package: a domain's HTTP handler lives in its own package alongside its entity, port, and service.

**Amended 2026-10-21.** Two domains are planned beyond `jails` and `storage`: `vms` (JD-019) and `firewall` (JD-020). `storage` gains write operations. Each follows the same shape when it is built, and not before.

### Rationale

Organizing by domain keeps each bounded context's rules, contract, and orchestration logic in one place instead of spread across several folders, and scales cleanly as new domains (storage) are added. `internal/system`'s execution primitives (`Command`, `CommandResult`, `CommandRunner`, `CommandError`) are the one deliberate exception — they are domain-agnostic and correctly live outside any domain package.

---

## JD-011 — State and Persistence

**Status:** Locked — amended 2026-09-21; expanded 2026-09-05 (was "Operation History")

Jail Deck has **no database**, and none of its currently scoped features require one.

State is classified four ways, and each kind has exactly one home:

**1. Operator configuration** — what the administrator sets. Bind address, port, pool name. Read from the environment (`godotenv`). Jail Deck reads this and never writes it.

**2. Application state** — what Jail Deck itself owns and must persist. Currently the operator password hash (argon2id) and any API tokens. Held in a state file that Jail Deck owns, **separate from operator configuration**, written atomically (temp file plus rename) with restrictive permissions.

Note this is a genuinely new capability: until authentication (JD-003), Jail Deck only ever *read* configuration. Writing a password change back into the operator's `.env` would destroy their formatting and comments, which is why the two are separate files rather than one.

**3. Derived state** — everything else. Not stored, because the system already holds it authoritatively:

| Question | Answer |
| --- | --- |
| Which jails exist, and are they running? | `jls` merged with `jail.conf`/`jail.conf.d` (JD-004) |
| How is a jail configured? | `jail.conf.d/<name>.conf` *is* the record |
| Which datasets and snapshots exist? | `zfs list` |
| What state is a template in? | Dataset exists? `base.txz` present in `media/`? `@base` snapshot exists? Those checks **are** the state machine |
| Which template was this jail cloned from? | `zfs get origin <dataset>` |
| When was it created? | `zfs get creation <dataset>` |
| Can this dataset be destroyed? | `zfs get clones` plus snapshot listing |
| Which consumer object does this jail belong to? | ZFS user properties on its dataset (e.g. `otter:instance`), set by the consumer, passed through and never interpreted by Jail Deck |
| What limits does this jail have? | Its `jail.conf.d` stanza and `rctl -l jail:<name>` |

Template metadata that is genuinely underivable — the patch level `freebsd-update` brought a template to, for example — is stored in a small file **inside the template's own dataset**, not in a central store. It then clones with the template, is destroyed with it, and cannot outlive what it describes.

**4. Recorded history** — what Jail Deck *did*. The append-only JSON-lines audit log (`internal/audit`). Jail Deck writes it and reads it back, which makes it look like application state, but it is **expendable**: deleting it costs the operator their history and costs Jail Deck nothing.

That difference is not a judgement call — it is already encoded in the code. A missing audit log is not an error: `Recent` returns an empty result and `Log` creates the file on its first write. A corrupt line is skipped and reading continues. A missing state file, by contrast, is a fatal startup error (JD-003), and a corrupt one is reported as corrupt rather than treated as absent, precisely so an operator is never told to set a new password when the real problem is a damaged file.

Nor is it derived state: `jls` and `zfs` can say what *is*, but nothing on the system can reconstruct who restarted a jail at 03:00 last Tuesday. It is recorded because it cannot be re-derived, and it is discardable because nothing depends on it.

Every mutating operation continues to be recorded in the append-only JSON-lines audit log (`internal/audit`): timestamp, operation, target, command, exit code, success/failure, whether the command timed out, and an error summary.

A timeout is recorded as its own field rather than inferred from the exit code, because a killed process and a command that could not start both report `-1`. Distinguishing them matters: one is Jail Deck giving up on the system, the other is the system rejecting the command.

New fields are added with `omitempty`, so lines written before a field existed decode as its zero value. That constraint is inherent to an append-only log: old records are never rewritten, so the reader must tolerate every shape the writer has ever produced.

**Where each kind lives:**

| Kind | Home | Configurable via |
| --- | --- | --- |
| Operator configuration | environment, `.env` | — |
| Application state | `/var/db/jaildeck/state.json` | `JAILDECK_STATE_DIR` |
| Recorded history | `/var/log/jaildeck/audit.log` | `JAILDECK_AUDIT_LOG` |
| Derived state | not stored | — |

`/var/db` is for data a program needs in order to function — lose the pkg database and pkg is broken. The audit log is not that, so it belongs in `/var/log` despite being machine-readable. Being read back by a program has never moved anything out of `/var/log`: `wtmp` is append-only, read by `last(1)`, rotated, and lives there.

**The consequence, accepted deliberately:** `/var/log` invites `newsyslog`, and after a rotation `GET /api/audit` sees only the current file. History appears to truncate, with no error and nothing in the response to say so. This is the cost of treating the log as a log, and it is preferred to filing it under `/var/db` to avoid an honest consequence. Should richer history matter later, the trigger is recorded below.

Rotation is otherwise safe by construction: `Log` opens with `O_CREATE|O_APPEND` on every write and closes immediately, so Jail Deck never holds a descriptor across a rotation and needs no `SIGHUP` reopen handling.

**Still open, with explicit triggers rather than vague intent:**

- **Metrics history.** Live values need no storage; a trailing window is served by an in-memory ring buffer that may die on restart. Durable time-series storage becomes necessary only when the requirement is a chart *over time* that survives restarts. That is the trigger — not "we have metrics." A Prometheus `/metrics` endpoint (2026-10-21) meets that requirement outside Jail Deck: Prometheus keeps the history, so the trigger only fires if the chart has to live inside Jail Deck itself.
- **Audit log at scale.** Filtering currently scans the whole file. For a single operator this is harmless for years. Log rotation is the cheaper answer and should be tried first; richer querying is the trigger for anything more.
- **Structured application logging**, distinct from the audit trail. Not designed.

**If a database is ever adopted, it must be a pure-Go driver.** SQLite is the obvious candidate, but `mattn/go-sqlite3` requires cgo, which forfeits the same property that ruled out PAM in JD-003: a FreeBSD binary cross-compiles from another platform in seconds with no toolchain. `modernc.org/sqlite` is pure Go and preserves it.

### Rationale

The flat-file audit log works and nothing forces a change today. But the stronger reason for having no database is not simplicity — it is correctness.

A database here would be a **second source of truth that can disagree with the first**. If a stored record says a jail exists and `jls` says it does not, the dashboard has to choose, and any choice is sometimes wrong. For an application whose entire purpose is showing the operator the true state of the system (JD-012, and the "thin abstraction" principle), a cache that can drift is a liability, not a feature.

Deriving state instead makes whole categories of bug impossible rather than merely unlikely. It also pays off in the awkward cases: a crash midway through template preparation leaves "dataset extracted, no `@base` snapshot" — which is a meaningful, recoverable, *automatically correct* state, obtained for free. A job table recording "preparation in progress" would, after the same crash, be confidently wrong.

ZFS in particular is already a metadata store. `origin` and `creation` answer provenance and timestamp questions that look like relational data, and they cannot drift because they are not records *of* the clone — they are properties *of* it.

This decision is therefore not "a database is premature." It is that most of what would go in one is better answered by asking the system, and the parts that are not — a password hash, an API token — do not need one.

---

## JD-012 — Native Integration

**Status:** Locked

Jail Deck integrates existing FreeBSD facilities rather than replacing them:

```
service · jls · jail · jexec · zfs · pkg · fetch · freebsd-update · sysrc
rctl · cpuset · ifconfig · pfctl · bhyve tooling (per JD-019)
```

The second line was added 2026-10-21 with VNET jails, resource limits, PF visibility and VMs (JD-017 to JD-020).

### Rationale

Jail Deck is an orchestration and visualization layer built on top of FreeBSD, not an alternative implementation of its administration tools.

---

## JD-013 — Readability Over Cleverness

**Status:** Locked

The project favors explicit, predictable, maintainable implementations over clever abstractions: standard library before external dependencies, small focused libraries, straightforward project organization.

### Rationale

Long-term maintainability is valued over short-term convenience. This is also why the domain-driven organization (JD-010) is scoped to the domains the code has actually needed — not speculative bounded-context ceremony ahead of real requirements.

---

## JD-014 — Command Execution and Timeouts

**Status:** Locked

**No command runs unbounded.** The runner applies `Command.Timeout`, or a package default when that field is zero. The deadline is created inside the runner rather than by callers, so a caller cannot forget to set one — and each command gets its own fresh deadline rather than sharing a budget with whatever ran before it.

**Jail Deck's timeout is a backstop, not the primary limit.** FreeBSD bounds jail operations itself, and it cleans up after its own timeouts; a process killed from outside leaves nobody to clean up. The chain, with the values in use:

```
rcshutdown_timeout    90s   rc.shutdown's own watchdog          FreeBSD default
exec.timeout         120s   jail(8) caps each exec.* command    host configuration
stop.timeout          10s   SIGTERM grace before removal        FreeBSD default
Jail Deck backstop   150s   jail lifecycle operations           code constant
Jail Deck default     10s   everything else, e.g. jls           code constant
```

The inequalities are load-bearing. `exec.timeout` must exceed `rcshutdown_timeout`, or a slow shutdown is cut short and — per jail(8) — the jail "will not be removed", leaving it running. The backstop must exceed `exec.timeout` plus `stop.timeout`, so FreeBSD's orderly path always completes first and the backstop only fires when FreeBSD's own limits have failed.

Two of these values live on the host rather than in Jail Deck, so establishing `exec.timeout` belongs to host setup, not to the binary.

**Mutating operations are detached from client cancellation.** An operator closing a browser tab must not abort a jail stop half way through. `internal/jails` drops the request's cancellation with `context.WithoutCancel` before calling the system; the runner still enforces the command's own timeout. Read operations keep the request context — cancelling a `jls` nobody will read costs nothing.

**A command is terminated as a process group.** The child is started with its own process group, cancellation sends `SIGTERM` to the group rather than to the single process, and a `WaitDelay` bounds how long the runner keeps waiting afterwards.

**A timeout is distinguishable from a failure**, at both boundaries: HTTP `504 Gateway Timeout` rather than `500`, and a dedicated `timed_out` field in the audit entry (JD-011). Cancellation is not a timeout and must not be reported as one.

### Rationale

Every part of this exists because the obvious version does not work.

**Killing from outside is worse than waiting.** `jail(8)` responds to its own timeouts by removing the jail and cleaning up; an external `SIGKILL` mid-shutdown leaves a jail half-stopped with no one responsible for the rest. Deferring to the native limits is JD-012 applied to failure handling, not only to the happy path.

**Signalling one process is not enough.** `service(8)` is a shell script that runs `/etc/rc.d/jail`, which runs `jail(8)`. Killing only the direct child orphans the rest, and those orphans inherit the output pipes — so the runner's `Wait` blocks until they finish anyway. Without the process group and the `WaitDelay`, a timeout bounds nothing at all; it merely changes which error is eventually returned.

**Cancellation and timeout mean opposite things.** A timeout is Jail Deck giving up on the system. A cancellation is the operator walking away. Collapsing them into one status would make the audit log lie about which happened, and the distinction is fragile enough that both the runner and the error mapping have tests pinning it.

**504 rather than 500.** Nothing broke; Jail Deck stopped waiting for something it does not control. `500` claims a fault that did not occur, and `503` claims the service itself is unavailable, which is also untrue.

**Timeouts belong to the runner, not to callers.** Callers wrapping contexts would mean a slow operation consumes the whole budget, leaving nothing for the verification step that follows it — precisely when knowing the jail's real state matters most. It would also make "unbounded" the default for any caller who forgets.

This decision is about bounding individual commands. How a legitimately slow flow is represented to the operator is JD-008's, and it is settled: the call returns `202` and the operator polls the template. The two meet at one point — a detached stage still runs under a timeout, just a much larger one than `jls` gets.

**Amended 2026-10-21 — exec.** The exec endpoint (JD-016) is the one place a caller supplies a command's timeout. It is capped by a server-side maximum, so a caller can shorten the bound but never remove it, and the output kept is capped in size.

**The caps, settled 2026-10-24: 60 seconds by default, 5 minutes at most, and 1 MiB of each stream.**

Five minutes because the thing exec is for is an in-jail bootstrap — `initdb`, a service enable, a config written — and those are seconds. The minutes-long work is building a *template*, which is detached and polled precisely so that nothing holds a connection open for it (JD-008). A cap exists to stop a caller removing the bound, not to second-guess a legitimate install; when five minutes is genuinely not enough, the answer is that the work belongs in a template or behind something the caller polls, not a longer HTTP request.

1 MiB because of what commands actually produce, measured in a real jail: `ps auxww` 1.4 KB, `pkg info` 1.3 KB, `pkg help install` 10 KB — and `find / -type f` **2.85 MB**, which is the shape of the mistake the cap is for. Anything above a mebibyte of text is not something a caller reads out of a JSON response; it is a file to write in the jail and fetch deliberately. Each stream is capped separately, and a truncated one says so rather than quietly ending early.

---

## JD-015 — Frontend Architecture

**Status:** Locked

Settles what JD-009 left to Phase 1b. The UI is a plain **Svelte 5 + Vite** single-page application in TypeScript, not SvelteKit. State is held in runes; routing is a small hand-written router over `history.pushState`; styling is plain CSS with custom properties on `:root`; the API client is a hand-written `fetch` wrapper that centralises the error shape and the 401 path.

The JSON API is served under **`/api`**. Everything else is the SPA: unknown non-`/api` paths return `index.html` so client-side routing works, while unknown `/api` paths return a JSON error. Static assets are served without authentication — the login view has to be reachable — while every `/api` route except login stays behind `RequireAuth` (JD-003).

The Vite dev server proxies `/api` to the Go process, so development and production are same-origin and the session cookie behaves identically in both.

`web/dist/.gitkeep` is committed so `//go:embed all:dist` succeeds on a fresh clone; the `all:` prefix is required because `embed` skips dotfiles, and a `dist/` holding only `.gitkeep` otherwise fails to compile. When `index.html` is absent the binary serves a page saying to run the frontend build, rather than refusing to start. The placeholder is deliberately not `index.html` itself: that is the path the build writes, so committing it would leave the tree dirty after every build and invite a build artifact into git. Build tags switching between embedded and on-disk assets were rejected: they double the build matrix and make `go build ./...` behave differently for a contributor than for CI.

### Rationale

SvelteKit's value is server-side rendering, adapters and file-based routing. An embedded single-binary SPA uses none of it — `adapter-static` with `ssr = false` is configuration to switch off features that were never wanted, and the conventions remain to be learned regardless. Plain Vite produces an obviously static bundle, which is what `embed.FS` needs, and keeps one layer between the author and the browser rather than two (JD-013).

The `/api` prefix resolves a collision rather than expressing a taste. Without it the page route `/jails` and the API route `/jails` are the same URL, separable only by the `Accept` header — which fails for `curl` with no `Accept`, and leaves `/jails/{name}` ambiguous between a detail page and a resource. `docs/ARCHITECTURE.md` already documented `/api/*`; this aligns the code with the document rather than the reverse. The cost is a breaking change for API consumers, acceptable pre-1.0 with one known consumer.

Plain CSS over a utility framework or component library: `docs/UI.md` asks for something that does not "feel like a marketing dashboard or generic cloud console", and a component library supplies precisely an opinion about appearance. Tokens on `:root` also make `prefers-color-scheme` nearly free.

TanStack Query, a generated client and polling are premature at two domains. Refetch-after-mutation suffices; a jail operation can run to the 150-second backstop (JD-014), so per-row pending state matters more than a cache.

### Still open

- How a multi-minute template preparation is represented in the UI. JD-008 settled the API half; the page is not designed.
- Table-first or card-first for the jails list; browser `confirm()` or a custom dialog; when dark mode arrives. All reversible, none blocking.

---

## JD-016 — Automation API Contract

**Status:** Locked — 2026-10-21

Jail Deck has a second kind of API consumer: a program on the same host, driving it as a host agent. The first is Otter Labs Cloud's per-node worker. The API is designed so such a client can retry safely and correlate what it did:

- **Idempotent create.** `PUT /api/jails/{name}` carries the full jail spec (JD-017, JD-018). Absent → create it, `201`. Present and matching → `200`, nothing changed. Present and different → `409` with a field-by-field diff; Jail Deck never reconciles a running jail towards a new spec on its own. `POST /api/jails` remains for the UI.
- **Confirmed destroy.** `DELETE /api/jails/{name}?confirm={name}`, and the same `confirm` parameter on every destructive storage call. The confirmation lives in the API, so it binds the UI and automation equally. It refuses when the datasets have clones or holds, and says which.
- **Exec.** `POST /api/jails/{name}/exec` with `{ "argv": [...], "timeout": "60s", "env": {...} }` returns stdout, stderr and exit code. It runs `jexec <name> argv...` through `CommandRunner`: an argument array, no shell, audited, bounded by JD-014. This is root inside the jail, which is no more than the API already implies (JD-001) — it is JD-007's "hand off to in-jail provisioning" made callable.
- **Correlation.** An `X-Request-Id` header is recorded in every audit entry the request produces, so the client's own job id links both audit trails.
- **Transport.** A unix socket listener (JD-002) with token auth (JD-003).

**Exec was built 2026-10-24**, measured on isengard, 15.1-RELEASE-p5. Four things the decision did not say:

- **`jexec` hands the jail the caller's entire environment.** Measured: a variable set on the Jail Deck process appears inside the jail, which means `/usr/local/etc/jaildeck/jaildeck.env` and whatever else the service was started with are readable by anything run through this endpoint. So every exec runs **`jexec -l`**, which replaces it with a clean login environment — `HOME`, `PATH`, `SHELL`, `USER`, `LANG` and nothing of the host's. The caller's own variables go on top.
- **A caller's variables are applied with `/usr/bin/env`, and `env` has no `--`.** Measured: `env FOO=bar -- cmd` fails with "No such file or directory", so there is no separator to end the assignments with. `env` instead treats *any* leading argument containing `=` as another assignment — so a command whose first argument held one would silently become `env` printing the environment rather than the program the caller asked for. That combination is refused, naming it, rather than run.
- **The timeout is real, not advisory.** `jexec` does not fork: the process *is* the command, inside the jail, so killing it kills the command. The runner already signals the whole process group (`Setpgid`), so a command that forked goes with it.
- **Exec is root in the jail and takes no user.** `jexec -l -U <user>` needs that user to have a home directory in the jail — measured: `-U nobody` fails at `chdir: /nonexistent` — and nothing in scope needs it. Root is what this API already implies (JD-001, JD-003).

**A non-zero exit is a `200`.** The exec succeeded; the thing it ran failed, and its exit code is the answer. That is the opposite of JD-023's rule for Jail Deck's *own* commands, where a non-zero exit is the API's failure to report — here the exit code is the payload, and a client that reads the HTTP status instead of `exit_code` is reading the wrong field.

**There is no stdin, and no shell.** Jail Deck runs an argument array; a caller who wants a shell passes `["sh", "-c", "…"]` and has chosen it deliberately, which is a different thing from Jail Deck interposing one. A command that needs input writes a file in the jail first.
- **Change policy.** Breaking changes are allowed before 1.0 but each is recorded under an **API** heading in the changelog. A client pins a Jail Deck version and runs contract tests before upgrading.

**The idempotent `PUT` was built 2026-10-24.** What was left to decide was the hard half: what "matching" means.

**It is the jail's own configuration file that answers.** Jail Deck renders the stanza the spec would produce — against the path the jail's dataset actually reports and the epair unit its existing stanza already claims — and compares that with the stanza on disk, setting by setting. Nothing about the comparison is a list of fields to check, so no field can be forgotten by a comparison that does not know about it: a parameter added to the allowlist next month is compared the day it is generated. It is also JD-011 read literally, because the file is what the host says the jail is (JD-004).

Settings rather than bytes. A stanza written by an older Jail Deck has its lines in a different order — the limits work moved `exec.poststop` below `exec.prestop` — and that is not a difference in the jail. Comments, blank lines and the quoting of a value are ignored for the same reason; everything else is compared, including a bare flag an operator added by hand, which appears as a setting with no value.

**Two things are not in the file, and are read where they live.** `template` is the root's clone origin, from `zfs get origin`; `autostart` is `sysrc -n jail_list`. A host that never set `jail_list` answers "unknown variable" and exits 1 — measured — which is an empty list rather than a failure.

**`start` is deliberately not compared.** It says whether to start the jail *once it has been configured*, which is an instruction about the create and not a property of the jail. Comparing it would make a jail an operator stopped for maintenance refuse every `PUT` until they started it again, and acting on it would be reconciliation — the one thing this decision rules out. The response reports whether the jail is running, and the client decides.

A jail with no file of its own in `jail.conf.d` is refused rather than compared, on the same grounds the destroy refuses one (JD-030): its block is in `/etc/jail.conf`, which belongs to the operator and which Jail Deck never writes.

### Rationale

**The desired state lives in the client, not here.** A platform like Otter has a desired-state model — that is its job. Jail Deck stays a desired-state-free executor and reporter, which is what JD-011 asks for. An idempotent `PUT` gives the client everything it needs from that position: after a crash it repeats the call, and the answer (`201`, `200` or `409`) tells it exactly where it stands, derived from the system rather than from a record of what Jail Deck thinks it did.

**Synchronous is better for automation, not worse.** Jail creation is fast (JD-008). A client with its own job queue gains nothing from a Jail Deck job handle except a second piece of state that can disagree with the first — which is why, when JD-008 finally did detach something, it still issued no handle: the template's own URL is what you watch.

**Generic primitives only.** Every capability here passes the scope test in `docs/SPEC.md`: an operator on their own box can use `PUT`, `exec` and `confirm` from a script just as well. Nothing in the API knows what a customer, a quota or a database is.

---

## JD-017 — VNET Networking Model

**Status:** Locked — 2026-10-21. Supersedes "VNET jails" in the SPEC's deferred list.

A jail spec may ask for VNET networking:

```json
"network": { "mode": "vnet", "bridge": "bridge-tenant", "private": true,
             "ip4": "10.64.0.23/22", "gateway": "10.64.0.1" }
```

- The epair is created in the generated stanza's `exec.prestart` and destroyed in `exec.poststop`, so a jail started with `service jail start` from a shell gets the same network as one started by Jail Deck.
- The host end joins the named bridge, as a `private` member when asked, so jails on the same bridge cannot reach each other at layer 2.
- The address and default route are set inside the jail.
- **The bridge is the operator's.** Jail Deck adds and removes only its own epairs; it never creates a bridge, adds a physical interface to one, or edits `rc.conf` network settings. Host Setup reports whether the named bridge exists.
- `ip4=inherit` jails remain supported, unchanged.

**Built 2026-10-24**, measured on isengard, 15.1-RELEASE-p5. Four things the decision did not say, settled by measuring:

- **The epair unit is fixed in the stanza, and Jail Deck picks it.** `ifconfig epair create` allocates a unit but prints only the `a` end, so the peer's name is not knowable in advance — and both are needed before the jail runs, by `vnet.interface` and by `exec.poststop`. The unit is chosen from what no interface uses *and* no jail configuration claims: the host answers for running jails, the files in `jail.conf.d` for stopped ones whose stanza will create a unit the moment they start. Two creates racing can still be handed the same unit; the loser's start fails at `already exists` and is cleaned up like any other failed start.
- **The cleanup is one command.** `ifconfig <host end> destroy` takes the jail end *and* the bridge membership with it, so the orphan sweep needs neither a `deletem` first nor the bridge's name — and has no second command that can fail after the first succeeded. `exec.poststop` is one line for the same reason.
- **A VNET jail's loopback starts down.** The stanza brings `lo0` up, sets the address and adds the route *before* `/bin/sh /etc/rc`, so the services rc starts find an interface that is already configured.
- **`private` isolates private members from each other, and only from each other.** Measured: private→private is blocked, private→non-private works, private→the bridge works. The sentence above is accurate only where every jail on the bridge asks for it; a jail sharing a bridge with a non-private member is not isolated from it.

**Amended 2026-10-30 — a host may filter bridge members.** Every measurement above, and those in JD-040 and JD-043, was taken with `net.link.bridge.pfil_member=0` and `pfil_bridge=0`, FreeBSD's defaults. With these defaults, PF never sees traffic between two members of one bridge, only traffic the host routes. A host may set `pfil_member=1` so that its own `pf.conf` can filter between members of one bridge, for example between two jails of one tenant. Jail Deck neither reads nor sets either sysctl. Per bridge(4), with `pfil_member=1`:
- bridged packets pass PF on the member interfaces (the epair's host end, a guest's tap), so the main ruleset applies to them;
- Jail Deck's anchor is unaffected: its filter rules are `on <bridge>`, which still matches only routed traffic;
- **"reaches" in these records then means "reaches unless the host's own rules say otherwise".** A private→non-private or non-private↔non-private path on one bridge can be blocked by a rule in `pf.conf` that names no interface. Nothing becomes reachable that was blocked: `private` still blocks private→private at the bridge.
- the setting is host-wide, so it applies to every bridge, the default VM network's included, and every bridged packet a stateful rule passes gets a state entry.

A VNET jail sets no `ip4.addr`, so neither `jls` nor its configuration reports an address for it and the jail listing shows none. The address is in the jail's own stack. A stanza cannot carry it as metadata either: an assignment jail(8) does not recognise is a hard error (`unknown parameter`), measured.

### Rationale

VNET gives each jail its own network stack, which is what makes a jail safe to hand to an untrusted workload: no shared `127.0.0.1` (the very risk JD-003 describes), its own firewall view, and isolation enforceable at the bridge. The line between what Jail Deck writes and what the operator writes follows the SPEC: jail creation may write what jail creation needs — the stanza and its epair — and nothing broader. A bridge is host network policy.

---

## JD-018 — Resource Limits and the Jail Parameter Allowlist

**Status:** Locked — 2026-10-21

A jail spec may carry limits and jail(8) parameters:

```json
"limits": { "memoryuse": "640M", "vmemoryuse": "1G", "maxproc": 100,
            "openfiles": 2048, "pcpu": 100, "cpuset": "0-3" },
"params": { "sysvshm": "new", "sysvsem": "new", "sysvmsg": "new",
            "devfs_ruleset": 4, "securelevel": 3, "enforce_statfs": 2 }
```

- **Limits** are rctl rules plus a cpuset, applied when the jail starts and removed when it stops. They require `kern.racct.enable=1`, a loader tunable that Host Setup checks and reports; Jail Deck refuses a spec with rctl limits on a host without it rather than creating a jail that silently runs unlimited.
- **Parameters** come only from an **allowlist**. The API rejects anything else, naming the parameter. The allowlist never includes `allow.mount*`, `allow.raw_sockets`, `children.max` above 0, or `vnet` combined with `inherit`.
- **devfs** references a ruleset number the operator installed. Jail Deck never appends to `/etc/devfs.rules` at runtime.
- **Child datasets and user properties** (JD-007, JD-004) are part of the same spec, so one `PUT` describes the whole jail.

**Built 2026-10-24**, measured on isengard, 15.1-RELEASE-p5. **Limits are applied by hooks**, which settles the question this decision left open, and six things it did not say were settled by measuring:

- **A hook that fails takes the jail down with it.** An `exec.poststart` command exiting non-zero makes jail(8) destroy the jail it has just created — measured with a deliberately invalid rule — so a jail whose limits could not be applied never runs. That is "refusing beats running unlimited" enforced by jail(8) itself, on every start, including the ones Jail Deck knows nothing about. `service jail start` still exits 0 throughout; the `jls` confirmation from JD-030 is what notices.
- **Rules outlive the jail.** A jail removed without `rctl -r` leaves its rules in the kernel, keyed to the name, and the next jail of that name silently inherits them — a rule can even be added for a jail that does not exist. So a create refuses a name that already carries rules, naming them and the command that clears them, and a destroy sweeps whatever is left the way it sweeps a leftover epair.
- **A start that fails part way through `exec.poststart` keeps the rules it had already added**, and `exec.prestop` does not run. Jail Deck removes them itself, as it does the epair.
- **`rctl -l jail:<name>` does not work** — "Operation not supported". The listing form for a jail subject is the bare filter, `rctl jail:<name>`, which exits 0 with no output when there are none and matches the name exactly rather than as a prefix. `rctl -r` on a name with no rules exits 1, "No such process", so the removal is only asked for when the listing found something.
- **`pcpu` takes `deny`, not `throttle`**, which is the reverse of what rctl(8)'s description of `throttle` suggests: `throttle` on a jail subject is "Operation not supported".
- **A `devfs_ruleset` the kernel has not loaded gives the jail the host's whole `/dev`** — `ada0`, `mem`, `kmem`, `io`, `bpf` — silently, while `jls` reports the ruleset number that was asked for. An unloaded number names an empty ruleset, and an empty ruleset hides nothing; a stanza with no `devfs_ruleset` at all gets the restricted set. The number is therefore checked against `devfs rule showsets` before anything is created. It is the one check here that exists for confinement rather than for accuracy.

The allowlist as built is nine parameters: `devfs_ruleset`, `securelevel`, `enforce_statfs`, `children.max` (`0` only, which is what "never above 0" comes to in practice), `sysvmsg`, `sysvsem`, `sysvshm`, `allow.chflags` and `allow.set_hostname`. Each carries its own rule — a range, an enumeration or a boolean — so a value out of range is refused as precisely as an unknown name. `allow.sysvipc` is deliberately *not* on it: the three `sysv*` parameters set to `new` give a jail its own IPC namespaces, which is the same capability without the host's.

Parameters Jail Deck writes itself — `path`, `host.hostname`, `ip4`, `vnet`, the `exec.*` hooks — are refused with a different message, naming the spec field that sets them instead. An operator writing `"params": {"path": …}` has made a different mistake from one writing `"params": {"allow.mount": true}`.

Two values are validated here rather than left to the host (JD-012), because the host's own refusal says nothing useful: a size like `640X` and a cpu list like `abc`. `cpuset` answers the second with "Resource deadlock avoided".

**Changing the limits of a jail that exists was built 2026-10-29** (#119): `PATCH /api/jails/{name}/limits`, measured first on isengard, 15.1-RELEASE-p5 (`capture-limits-induced.sh`, a jail rooted at `/` with no dataset):

- **Every limit takes effect on a running jail at once.** None waits for a restart: a `pcpu` deny throttled a busy process to about 41% within seconds, and `cpuset -l <list> -j <name>` moved the jail's threads that were already running elsewhere. `cpuset -l all` unpins.
- **`rctl -a` for a resource that already has a deny rule replaces it**, so a changed value is never a moment without a limit. A rule with another action, an operator's `log`, is a separate rule. **`rctl -r jail:<name>:<resource>:deny`** removes that rule alone and keeps the `log` one. Re-adding a rule that is there changes nothing, so the stanza's hooks applying it again at the next start do not double it.
- **Lowering a limit below what the jail uses is done, and warned about, not refused.** A lower `maxproc` keeps the processes already there and refuses the next fork ("Cannot fork"). A lower `memoryuse` stopped no process and did not refuse the next allocation within the seconds watched. The answer names what the jail uses against the new limit.

**This is the one rewrite of a jail's stanza Jail Deck makes, and it is bounded to the hooks it wrote.** Every `exec.poststart` and `exec.prestop` line is replaced, nothing else is touched, and a stanza whose hooks carry a command Jail Deck did not write is refused with `409` rather than have that command lost. Rewriting a generated stanza gives byte for byte the file a create with the new limits would have written, so the jail matches its new spec under `PUT` (JD-016). The file is replaced by a rename, and only while it still says what was read. The header every stanza opens with said Jail Deck never rewrites the file; it now says what it does rewrite, and a rewrite replaces the old paragraph.

**Kernel first, then the stanza, and both or neither.** The kernel is the half that can refuse: a cpu the host does not have is "setaffinity: Invalid argument". So each limit is changed live, one audited step at a time, and the stanza is written only once all of them took. A step that fails, or a stanza that cannot be written, takes back the steps already made, newest first. A stopped jail gets the stanza alone, and rules still keyed to its name are named in the answer. A patch names only what changes, and `null` removes a limit. A `0` or an empty string is refused, because "absent means unchanged" makes them ambiguous where "absent means none" in a spec does not.

### Rationale

**The allowlist is the API's security boundary.** A token holder can already do anything root can (JD-003), but the API should not make it *easy* to create a jail that can escape its own confinement. A denylist fails open the day jail(8) gains a parameter; an allowlist fails closed.

**Refusing beats running unlimited.** A jail that was asked for a 640M memory limit and silently got none is worse than an error: the operator believes something that is false.

### Settled

- **Limits are applied by `exec.poststart` and removed by `exec.prestop`**, as this decision leaned. Measuring made the case stronger than the original reason: a jail started from a shell gets the same limits, *and* a jail whose limits cannot be applied does not start at all. The adapter would have had to re-implement both, and could only have managed the second by stopping a jail it had just started.

### Still open

- `allow.raw_sockets` is refused for every jail. That is right for one sharing the host's network stack and arguably too strict for a VNET jail with its own. Revisit when something actually needs `ping` inside a jail.

---

## JD-019 — Virtual Machines (bhyve)

**Status:** Locked — 2026-10-25. Scope locked 2026-10-21; mechanism **A, `vm-bhyve`**, chosen by the spike below (#17)

**Scope (locked).** Jail Deck gains a `vms` domain mirroring jails: list and inspect; create from an image template with CPU, memory and cpuset sizing, a zvol disk and a cloud-init seed; start, stop, restart, destroy with `confirm`; a tap on an operator-owned bridge, as JD-017 does for epairs; serial console through the API later. VM state is derived from the system, never stored (JD-011). The host prerequisite is `VT-x` with `EPT` and `UG` in `dmesg`, reported by Host Setup.

**Mechanism (open).** JD-005 chose `service jail` because it is the standard administrative interface. bhyve has no equivalent in base. The candidates:

| Option | Fit | For | Against |
| --- | --- | --- | --- |
| **A. `vm-bhyve`** (`sysutils/vm-bhyve`) | JD-005/JD-012: drive an established admin tool; its per-VM config files and datasets are derivable state | Mature; supervision, taps, UEFI, ISO and cloud images; cloud-init support (to verify) | A dependency outside base; its maintenance cadence needs checking |
| **B. Direct `bhyve(8)` + `bhyvectl` + `daemon(8)`** | JD-012: base tools only | Full control; no extra dependency; the most to learn | Jail Deck owns supervision across its own restarts, tap lifecycle and host reboots — more code |
| C. libvirt | Weak: a daemon and abstraction foreign to FreeBSD conventions | Feature-rich | Heavy runtime dependency; needs `libvirtd`; cgo bindings |

Spike A and B at the start of the Virtual Machines milestone, then lock this decision. Leaning **A** for consistency with JD-005, unless the spike shows gaps in cloud-init or maintenance. **C is rejected.**

### The spike, 2026-10-25 (#17)

The same Debian 13 cloud image (`debian-13-genericcloud-amd64`, checked against Debian's `SHA512SUMS`) was built both ways on isengard, 15.1-RELEASE-p5. Each guest had a 4 GiB zvol, a cloud-init seed, a tap on an isolated bridge with no physical member, 1 vCPU and 1 GiB. isengard was returned to a recorded baseline afterwards — interfaces, datasets, modules, packages, sysctl and a byte-identical `rc.conf` — and its jails and the Jail Deck service ran untouched throughout.

**The lab VM could not host it.** bhyve nested under the laptop's KVM froze the whole VM the moment the guest ran, and QEMU refused to continue it ("Resetting the Virtual Machine is required"). bhyve work is tested on isengard.

**Cloud-init works, with the seed exactly as specified.** `makefs -t cd9660 -o rockridge -o label=cidata` writes the volume ID as **`CIDATA`** — ISO 9660 upper-cases it — and Debian's cloud-init found it anyway (`nocloud`). It applied the hostname, a static address and an SSH key in both approaches. `vm-bhyve` builds its seed with the same `makefs` invocation. A cold boot reached SSH in 15–20 seconds.

**What running bhyve needs, measured — the list direct bhyve would make Jail Deck own:**

| | measured | direct bhyve | `vm-bhyve` |
| --- | --- | --- | --- |
| guest reboot | bhyve **exits 0** and is gone | Jail Deck reruns it | `vm-run` reruns it: back in 17 s |
| guest poweroff | bhyve **exits 1** | Jail Deck stops | `vm-run` stops |
| bhyve's error, or its instance destroyed underneath | **exits 4** | Jail Deck decides | `on_fault`, default stop |
| after any exit | the instance **stays in `/dev/vmm`** until `bhyvectl --destroy` (rerunning without it reuses it) | Jail Deck destroys it | `vm-run` destroys it |
| the tap | bhyve accepts **only `tapN`** — a renamed tap is refused, so a VM cannot own its tap by name | Jail Deck allocates and labels | a fresh tap per run, described `vmnet/<vm>/<n>/<switch>`, destroyed on stop |
| the MAC | cloud-init matches the NIC by it, so it must not change | Jail Deck persists one | written into the guest's config |
| host-side stop | SIGTERM is the ACPI power button: a booted guest powered off in 4–5 s. **It is ignored before the guest OS is up** — measured in both | Jail Deck times out and forces | `vm stop`, then `vm poweroff` (`bhyvectl --force-poweroff`) |
| host boot | nothing starts a guest | Jail Deck's own startup | `rc.d/vm` starts `vm_list` (read from the code; isengard was not rebooted) |
| console | — | Jail Deck sets up `nmdm` | an `nmdm` pair per guest |

The exit statuses are bhyve's own, and `vm-run`'s handling of them was read in its source and then observed: restart on 0, stop on 1 or 2 unless `vm restart` asked otherwise, `on_fault` for anything else. Direct bhyve is not "fewer moving parts" — the parts are the same, and the supervisor has to be a process that outlives Jail Deck. That is `vm-run` written again, in Go or in shell.

**Maintenance looked abandoned and is not.** The original `churchers/vm-bhyve` has had no commit in a year; it moved to **`freebsd/vm-bhyve`**, which had a commit four days before the spike and at least a hundred in the year before it. FreeBSD's package is 1.7.5. A check of the first repository alone would have recorded the opposite conclusion.

**Size.** `vm-bhyve` is 6,767 lines of shell, 1,124 of them `vm-run`. It covers far more than Jail Deck needs — VNC, passthrough, grub, other guest types — and none of that is code Jail Deck carries.

### Decided: A, `vm-bhyve`

Every row of that table is needed whichever approach is taken. `vm-bhyve` does all of it and is actively maintained, and driving it is the JD-005 position: an established administrative tool, its per-guest files and datasets read as derivable state.

**The constraints the spike found, which the milestone's design has to keep:**

- **`vm start` does not detach.** It returns at once, but `vm-run` and its bhyve stay in the caller's process group and session — measured. Jail Deck's command runner puts each command in a process group of its own and kills that group on a timeout, so `vm start` runs under `daemon(8)` (or `setsid`), never as a plain child. Direct bhyve under `daemon(8)` was in its own session; `vm start` was not.
- **`vm-bhyve` must be an enabled service.** It refuses to run without `vm_enable="YES"` and a `vm_dir` in `rc.conf`, and it starts `vm_list` at boot. Both are the operator's, like `jail_list` — Host Setup reports them, as it reports racct.
- **It owns every bhyve on the host.** Its shutdown `stopall` "will also stop instances not started by vm-bhyve" (its own comment). Jail Deck never starts bhyve any other way on a host that uses it.
- **Images are zvols that Jail Deck writes or clones.** `vm-bhyve`'s cloud-image import needs `qemu-img` (`sysutils/qemu-tools`) even for a raw image. It is not used: `vm create -C` without `-i` builds the guest and its seed, and the disk was filled directly — measured. That keeps image templates on the release-template pattern (JD-027) and takes no `qemu-tools`. *Built in JD-037, which found that the disk has to be filled with GEOM kept out of it: `volmode=dev`.*
- **A stop has a deadline.** `vm stop`, a timeout, then `vm poweroff`, because the power button is ignored until the guest has booted. *Built in JD-036, which also found that a guest with no OS, sitting in UEFI, answers the button at once: what ignores it is an OS that is still booting.*
- **Its network config adds `dhcp6: true` and `accept-ra: true`** to a static IPv4 address. Harmless on an isolated bridge and worth knowing on one that is not.
- **State is read, not kept** (JD-011): `vm list`, `/dev/vmm`, the `vm-run` process, the guest's dataset and configuration, and a tap found by its description.

### Rationale

Jail Deck's owner needs Linux VMs on the same host as the jails, managed the same way. Excluding bhyve was a scope choice, not a technical one, and the reason for it — not chasing Sylve feature-for-feature — still holds: VMs come in because a real consumer needs them, with the smallest surface that serves it.

---

## JD-020 — Firewall (PF) Scope

**Status:** Locked — 2026-10-21

PF support grows in phases, and one thing is never done:

| Phase | Capability | Commands |
| --- | --- | --- |
| **1. Visibility** (read-only) | Loaded ruleset with counters, anchors, tables and their contents, state count, PF enabled or not, recent `pflog` lines | `pfctl -s rules -v`, `-s Anchors`, `-s Tables`, `-s info`, `-t <table> -T show` |
| **2. Tables** | Add or remove addresses in named tables the operator declared in `pf.conf` | `pfctl -t <table> -T add/delete` |
| **3. Owned anchors** | Load rules into `jaildeck/*` anchors that `pf.conf` includes once; validate with `pfctl -nf` before loading and roll back on failure | `pfctl -a jaildeck/<n> -nf … && pfctl -a jaildeck/<n> -f …` |
| **Never** | Write `/etc/pf.conf`, or toggle `pf_enable` | — |

Phase 1 is a planned milestone. Phases 2 and 3 wait for a real need.

### Rationale

The firewall policy is the most security-critical file on the host. The operator keeps authorship of it; Jail Deck may only work inside boxes the operator explicitly opened — a table they declared, an anchor they included. This is the deliberate opposite of overwriting `pf.conf`, as Sylve does. Sylve's validate-then-rollback idea is worth adopting for phase 3.

Read-only visibility comes first because it is useful immediately and costs nothing in risk: a consumer like Otter uses a static, address-based policy in `pf.conf` that never changes per tenant, and only needs to *see* that it is loaded and matching.

---

## JD-021 — ZFS Pool Choice and the Jails Dataset Layout

**Status:** Locked — 2026-10-22

The layout is fixed: `<pool>/jails` mounted at `/usr/local/jails`, with `media`, `templates` and `containers` beneath it inheriting that mountpoint. JD-006 names those paths; this decision is about *which pool* and *what may be done to get there*.

**Jail Deck never guesses the pool.**

| Pools imported | `JAILDECK_ZFS_POOL` | Result |
| --- | --- | --- |
| one | unset | adopted |
| several | unset | `zfs_pool` **fails**, listing them |
| any | names a listed pool | that pool |
| any | names an absent pool | `zfs_pool` **fails**, listing them |
| none | — | `zfs_pool` **fails** |
| no ZFS — `zpool` exits non-zero | — | `zfs_pool` **fails** (JD-006) |

A pool that cannot be chosen **fails the check but never refuses startup**: listing and running jails do not need the layout, and a readiness report that cannot be reached is useless.

**Ensure, never clobber.** `PUT /api/host/layout` and `jaildeck init` are one service method. It creates only what is missing, parent first, and when nothing is missing it runs no `zfs create` at all. Two states refuse the whole request before anything is created:

- a layout dataset that **exists but is mounted somewhere else**
- a **missing** layout dataset whose expected mountpoint **another dataset already holds** — on any pool, the selected one included

Both are a `409` naming the datasets. Jail Deck will not move a mounted dataset, and will not mount a new one over an existing one: either may hold live jails. Checking the second costs a read of every pool whenever anything is missing, so one unreadable pool makes the layout check `unknown` rather than `fail` — losing the answer is the right way to fail here, because the wrong answer is "run `jaildeck init`".

Afterwards the layout is read back and reported as the system shows it, not as the request believes it made it (JD-011).

Two things are **not** detected. A plain directory with content at a layout path: the `HostSystem` port has no file-system method, and creating the parent would mount over it. And ZFS's own `mounted` state, as opposed to the `mountpoint` property — that needs real captured output before a parser is written for it.

### Rationale

Both rules come from the deployment host's own topology, not from caution in the abstract.

`zpool list` prints `backup`, `tank`, `zroot` on isengard, and the first of those holds a `zrepl` replica of the jails layout with **every mountpoint `none`**. Adopting the first pool printed, or matching the layout on dataset names, reports a fully provisioned host whose datasets are mounted nowhere. Hence an explicit pool, and a layout check that compares mountpoints against **full dataset paths** — another host has a pool called `media`, which is also one of the layout's names.

The mount-over refusal is the same host read the other way round. That replica lives at `backup/isengard/tank/jails`, not `backup/jails`, so with `JAILDECK_ZFS_POOL=backup` the layout is simply *missing* — and creating `backup/jails` with `mountpoint=/usr/local/jails` would have mounted it over the live `tank/jails`, where the jails actually run. The readiness remedy would have been `jaildeck init`: the report would have told the operator to do it.

---

## JD-022 — Matching a Jail to Its Datasets

**Status:** Locked — 2026-10-23

A dataset belongs to a jail when it is **mounted at the jail's `path` or under it**. The jail's own dataset is the one mounted exactly there; everything deeper is a child. Where two jail paths both match, the longest wins, so a jail nested inside another's directory keeps its own datasets.

The alternative was the naming convention — `<pool>/jails/containers/<name>`, which JD-021 fixes and host readiness already enforces. Mountpoint matching was chosen because it is **truthful rather than conventional**: it works for a jail placed outside that layout, and a jail not on ZFS at all reports nothing instead of reporting the datasets of whatever happens to carry its name. A jail whose stanza sets no `path` matches nothing rather than everything.

**Sizes cross the API as exact bytes.** `zfs list` prints `1.41G` and `897G` unless given `-p`; those cannot be compared or totalled, and the API is read by automation first (JD-016). Formatting a byte count for a human is the web interface's job. `referenced` routinely exceeds `used` on a jail cloned from a template, because a clone still refers to the template's blocks — the reason JD-007 puts quotas on a child dataset.

**The read is batched per host, never per jail**: one `zfs list` and one `zfs get`, scoped to `JAILDECK_ZFS_POOL` when the operator set one and to every imported pool when they did not. Widening rather than adopting a pool by guesswork is deliberate: judging whether a pool is usable belongs to host readiness (JD-021), and a second opinion here is how the two would come to disagree.

**A failed storage read degrades the listing instead of failing it.** The jails come back without their datasets and the reason is logged at `WARN`. Seeing a stopped jail is how an operator starts it (JD-004), and an unreadable or suspended pool must not take that away.

**The consequence, accepted deliberately:** absent storage in a response means either "this jail has none" or "ZFS could not be read", and nothing in the response tells the two apart. The log does. Should a client ever need to distinguish them, the cheap fix is a field added with `omitempty`, as every other addition here has been.

### Rationale

Both halves of this are the same choice twice: prefer what the system actually reports over what it is supposed to look like. A convention-based match is a second source of truth about where a jail's data lives, and JD-011 rejects those for the same reason — the moment it disagrees with the mount table, the dashboard has to pick, and either answer is sometimes wrong.

**Known duplication, recorded rather than fixed:** `host.HostSystem` reads `zfs list -H -o name,mountpoint -r <pool>` for the layout check while `storage.StorageSystem` reads the same datasets with their sizes. Two commands where one would do. Readiness predates the storage domain and its fixtures are tested against the narrower command; folding one into the other is worth doing when something else makes that code move.

---

## JD-023 — ZFS Property Writes

**Status:** Locked — 2026-10-23

Jail Deck writes two kinds of ZFS property, and the difference decides everything else.

**Native properties are allowlisted, and the list is five long:** `mountpoint`, `refquota`, `recordsize`, `compression`, `atime`. This ZFS reports **108 properties, over sixty of them editable**, and the editable set includes `sharenfs` (which would publish a jail's filesystem over NFS), `canmount` (which would stop it mounting), `exec`, `setuid` and `devices` (mount-time security semantics), `jailed` (ZFS delegation) and `keylocation` (encryption). An allowlist exists so that widening it is a deliberate, reviewed act rather than whatever `zfs` happens to permit, which is why it starts at the five the consumer actually needs.

`quota` is deliberately **not** among them. JD-007 puts the limit on `refquota` because a clone's `referenced` space includes the template's blocks; offering both invites the mistake that decision exists to prevent.

**`mountpoint` is settable exactly once, at creation.** Changing it on a running jail's dataset remounts it elsewhere and leaves the jail looking at a directory no longer backed by what it was. So there are two lists: everything may be set by `zfs create`, and everything but `mountpoint` may be changed afterwards — growing a quota being the ordinary operational need with no other path through this API. Asking for a mountpoint an existing dataset does not have is **409 with both values**, not a silent move: the caller is describing a different dataset than the one that is there.

**User properties are passed through and never interpreted** (JD-011). The only rule is ZFS's own — the name contains a colon — plus one of this code's: no equals sign or whitespace in the name, because `zfs set` takes `property=value` as a single argument. The value is not inspected at all.

**Native property *values* are not validated either.** `zfs` answers `recordsize=7K` with "must be power of 2 from 512B to 16M", and nothing written here would say it better (JD-012). Re-implementing those rules would only add a second opinion that can be wrong on its own.

**A command that ran and exited non-zero is reported as 400, not 500.** A client told 500 will retry a value that can never work, which defeats JD-016's retry contract. The distinction available is only "ran and exited non-zero" against "never ran or timed out" — both of the latter report exit code `-1` — so a genuinely server-side refusal such as permission denied also reports 400. `zfs`'s own sentence is in the body either way, which is what the operator reads.

**Writes are idempotent and audited.** `PUT` creates or converges; a repeat is `200` with `created: false`. Updatable properties are applied rather than compared first: deciding "10G is already 10G" would mean parsing a size this package has no business interpreting, and setting a property to the value it already holds is a no-op in ZFS. Every command writes one audit line with the command itself, so `zfs inherit`'s one-property-per-call shape really does produce one entry per removal.

### Rationale

The two kinds of property are not two flavours of the same thing. A native property changes how the filesystem behaves and is Jail Deck's responsibility; a user property is a string the consumer owns and Jail Deck is merely a courier for. Treating them alike would mean either validating tags nobody has the right to validate, or letting `sharenfs` through because it arrived in the same map.

**Verified on isengard, not only in tests.** Creating `tank/jails/containers/ottermq/data` with `refquota=2G` through the API put the quota where JD-007 says it belongs: `df` **inside the running jail** reports 2.0G rather than the pool's 897G, with the mount point shown as `[restricted]` by `enforce_statfs`. That is the behaviour the whole arrangement exists for.

### What is reported back — added 2026-10-23 (#55)

The read side is the same allowlist pointed the other way. Each dataset in a jail's listing carries the four native properties **it sets locally**, as the strings `zfs` prints, so a `refquota` reads `2G` and a client can send that same value back.

**Not the value in effect — the value this dataset sets.** A property inherited from the dataset above is absent. ZFS reports it on a `zfs get` without `-s local`, and showing it would be friendlier right up to the moment someone edits it: the write would create a *local override* on the child rather than change the setting they were looking at, and the parent would go on applying its value to every other dataset beneath it. An absent property is an honest "this dataset does not decide that".

It costs nothing to read. `Inventory` already runs one `zfs get -H -r -o name,property,value,source -s local all` for the tags; the native properties were in that output all along and were being discarded.

**Not every native property, the same four.** `canmount` is set locally on real datasets and is outside the list for the reason it is outside the write list: it would stop a jail's dataset mounting. Reporting the set Jail Deck is willing to write keeps one answer to "what can I change here".

`mountpoint` is the exception on both sides — reported as its own column, and never written to an existing dataset.

---

## JD-024 — Snapshots: Recursion, Ordering and Refusal

**Status:** Locked — 2026-10-23

**A jail-level snapshot is recursive; a rollback cannot be.** `PUT /api/jails/{name}/snapshots/{s}` runs `zfs snapshot -r`, taking the jail's dataset and every child **at one point in time** — verified on the deployment target, where one call produced `ottermq@before-upgrade` and `ottermq/data@before-upgrade` sharing `createtxg 186346`. That atomicity is what JD-007's re-clone path needs: a jail's root replaced from a newer template while its data dataset stays consistent with the moment the root was captured.

Rollback gets no such treatment, because ZFS offers none. `zfs rollback` has no flag that descends into children, and its own `-r` means something else entirely — "destroy the snapshots newer than this one". So a jail-level rollback returns the jail's own dataset and **leaves its children where they are**. This is visible in practice: a recursive snapshot followed by a jail-level rollback leaves the child's snapshot of the destroyed name still present. Rolling a child back is its own call, which is the honest shape — for a jail whose state lives in a child, rolling the data back without touching the userland is usually what was wanted anyway.

**Ordering is by transaction group, never by timestamp.** `creation` has second granularity, so two snapshots taken in the same second tie on it, and "which of these is newer" is exactly the question that decides what a rollback destroys. `createtxg` is ZFS's own total order and never ties. It is in the API as `create_txg` for the same reason: a client deciding what is newer needs it too.

**Refusals are decided before anything destructive runs.** What blocks a destroy is asked structurally — `zfs get clones` and `zfs holds` — rather than read out of the error `zfs destroy` would raise. Two reasons: parsing a refusal means depending on its wording, and more importantly a check that happens first is a refusal, while one that happens after is a report of something already attempted. The commands' own failures are still mapped, as defence in depth.

- **Newer snapshots** block a rollback, which names every one it would destroy. `destroy_newer=true` accepts losing exactly those. Two parameters rather than one, because `confirm=` and "yes, lose those" are different questions.
- **Clones and holds** block both a destroy and a rollback, and **cannot be overridden through this API at any level of insistence**. Getting past a clone needs `zfs destroy -R`, which takes the clone with it; a hold exists precisely to say "not this one". Releasing a hold or destroying a clone is a separate, deliberate act with its own blast radius.

**`confirm=` is the snapshot's full `dataset@snapshot`**, not the word already in the path. A script looping over jails with one snapshot name in a variable would otherwise confirm every one of them by accident, which is the failure the confirmation exists to prevent (JD-016). The expected value is in the error message: this guards against a mistake, not against a client that can already list the snapshots.

### Rationale

Every part of this is the same preference stated four times: let the system answer, and ask it before acting rather than after. `createtxg` over a timestamp, a structured dependency check over a parsed error message, a refusal that names what is in the way over one that just says no, and a confirmation specific enough that it cannot be satisfied by accident.

The one place that preference yields is recursion, and it yields to the tool: `zfs snapshot` can take a jail atomically and `zfs rollback` cannot put one back the same way. Pretending otherwise — looping over the children and calling it a recursive rollback — would offer an atomicity that does not exist.

---

## JD-025 — Moving a Dataset Out of a Jail

**Status:** Locked — 2026-10-23

Destroying a jail takes its children and their snapshots with it (JD-007), so a dataset worth keeping has to **stop being a child** before the jail goes. Moving it is three commands, in this order, each audited on its own:

```
zfs rename -u  <jail>/data  <pool>/jails/retained/<name>
zfs unmount                 <pool>/jails/retained/<name>
zfs mount                   <pool>/jails/retained/<name>
```

**`-u` is the whole design, and it is not optional.** A plain `zfs rename` unmounts the dataset and remounts it at its new mountpoint inside the same command. On a running jail that is the filesystem disappearing from under a live process, decided by `zfs` rather than by anyone. Measured on the deployment target: after a plain rename of a running jail's data dataset, `ls /data` inside that jail answered `No such file or directory`. With `-u` the rename is invisible — the mount stays exactly where it was and the jail keeps reading and writing — and moving it becomes a separate step that happens when this code says so.

**But the move is still completed, in the same call.** `-u` alone leaves the dataset named in one place and mounted in another, and a jail with a foreign filesystem mounted inside it **cannot be destroyed**: `zfs destroy` answers `pool or dataset is busy`. A half-moved dataset therefore blocks the one thing this feature exists to enable. Both shapes were measured; the difference is the reason the unmount and the mount are not left to the caller.

The cost, accepted: a running jail loses that path at the unmount. The workflow this serves starts by stopping the jail, and the response says `remounted: true` so a caller knows the filesystem moved rather than only the name.

**The destination is `<pool>/jails/retained/<name>`, created on demand.** It sits beside `media`, `templates` and `containers` so that one destroy of `<pool>/jails` is still the whole story, and the pool is taken from the dataset being moved rather than from configuration — a dataset is already on exactly one pool, and that is the one its retained sibling belongs on. It is deliberately **not** added to the layout host readiness checks (JD-021): a host that has never retained anything is not missing something.

The name is given by the caller, not derived from the jail. Retained names share one namespace per pool, so two jails whose data datasets are both called `data` would collide under any derivation; being asked for a name makes that collision the caller's to resolve, and a `409` when it is already taken.

**A dataset that was not mounted is renamed and left alone.** Mounting it would be a change nobody asked for, and `zfs mount` on something already mounted is an error rather than a no-op — as is `zfs unmount` on something that is not. The mount state is therefore read before the rename, as its own question.

### Rationale

The whole decision is about who chooses the moment a filesystem disappears. `zfs rename` will choose it for you, inside a command whose name says nothing about mounting. `-u` takes that choice back, and completing the move in the same call means the caller still gets one operation with one outcome rather than a state they can forget to finish.

**Verified end to end on isengard**, with a jail configured for the purpose and never started: retain the data, `zfs destroy -r` the jail (which succeeded, where the half-moved form had failed `busy`), recreate the jail's dataset, restore the data — marker file and `refquota` both intact, mounted back where they belonged.

**Amended 2026-10-29 — a mountpoint set on the dataset itself (#121).** The three commands above are right for a child that **inherits** its mountpoint. One whose `mountpoint` is set locally — inside the jail, as Jail Deck allows: `<jail>/var/db/postgres` — keeps it through the rename, because a local property travels with the dataset. Measured on isengard, in a scratch tree shaped like Jail Deck's (`capture-retain-mountpoint-induced.sh`, fixtures `ret_*`): after the rename, unmount and mount, the retained dataset was mounted back at `<jail>/var/db/postgres`, and `zfs destroy -r` on the jail failed with `pool or dataset is busy` — the half-moved state this decision exists to prevent.

So such a child is moved differently, and every step is audited:

```
retain:   zfs rename -u <jail>/pg <pool>/jails/retained/<name>
          zfs unmount <pool>/jails/retained/<name>
          zfs set jaildeck:mountpoint=var/db/postgres <pool>/jails/retained/<name>
          zfs inherit mountpoint <pool>/jails/retained/<name>
restore:  zfs rename -u <pool>/jails/retained/<name> <jail2>/pg
          zfs unmount <jail2>/pg
          zfs set mountpoint=<jail2 path>/var/db/postgres <jail2>/pg
          zfs inherit jaildeck:mountpoint <jail2>/pg
```

- **The record is relative to the jail,** not the old path, so a restore into another jail — the point of retaining — puts it at the same place inside *that* jail. A record that climbs out of the jail (`..`, anyone can set the property) is refused, and so is retaining a child whose local mountpoint is outside its jail.
- **No `zfs mount` follows the inherit or the set.** Measured: both mount the dataset at its new mountpoint by themselves, even one that was not mounted, and a `zfs mount` after them fails as already mounted. The mount state is therefore read again rather than assumed, and a dataset that was not mounted is unmounted again — left as it was found, as above.
- **Measured end to end in the scratch tree:** the jail destroyed cleanly once the child was retained this way, and the restore into a second jail mounted it at that jail's `var/db/postgres` with its marker file intact. The tree sat beside `<pool>/jails`, so the host's replication of that tree did not copy it; not run through the API for the same reason.

**Amended 2026-10-29 — the end of a retain, and a child on its own (#120).** A retained dataset is destroyed with `DELETE /api/retained/{name}?confirm={name}`, and one child of a jail with `DELETE /api/jails/{name}/datasets/{child}?confirm={child}`, leaving the jail. Until then the end of a retain was a root shell. Measured on isengard, 15.1-RELEASE-p5, in a scratch tree beside `<pool>/jails` (`capture-destroy-dataset-induced.sh`):

```
zfs unmount   <dataset>          only when it is mounted
zfs destroy -r <dataset>         -r only when it has snapshots; never -R
```

- **Snapshots go with it,** and are named before and after: in `GET /retained`, in the confirmation, and in the answer. Without snapshots the destroy is bare, so one taken since they were read makes zfs refuse rather than `-r` taking it unlisted.
- **Refused with `409` before anything runs** for a hold or a dependent clone on any of its snapshots — zfs refuses both itself, but only by failing — and for **a dataset of its own**, which zfs does *not* refuse: `zfs destroy -r` took `retained/kept/inner` without a word. A destroy that names one dataset destroys that one.
- **A child is refused while its jail runs.** zfs does not refuse it: a child mounted in a running jail with nothing open on it was unmounted and destroyed, and the jail lost that path from under whatever it ran. `busy` comes only from an open file, which is not the same as unused. The window between the check and the destroy is one `zfs list`.
- **The unmount is its own step, first.** `zfs destroy -r` destroys the snapshots before it unmounts, so one refused as `pool or dataset is busy` — a host process with a file open on it — had already lost them: measured, the dataset left and its `@one` gone. A busy `zfs unmount` refuses with nothing destroyed. A destroy that fails after the unmount mounts it again.
- **Only what the path names:** a retained name and a child name are one path segment (`checkChildName`), under `<pool>/jails/retained` and under the jail's own dataset. `404` when it is gone, so a client repeating the call after a timeout can tell.
- **Checked through the API on isengard**, a branch build on its own port with `JAILDECK_ZFS_POOL` pointed at a scratch tree outside `<pool>/jails`, so replication copied nothing: every refusal above, the destroy and the `404` after it for both, a running hand-written jail refused with its marker file intact, and a busy child keeping its snapshot until the holder went.

---

## JD-026 — Re-cloning a Jail's Root

**Status:** Locked — 2026-10-23

A jail's root is a clone of a template snapshot (JD-007), so upgrading one means replacing that root with a clone of a newer snapshot. Everything the jail is supposed to keep lives in a child dataset, and the child has to survive the replacement.

The sequence, in this order, and the order is the design:

```
stop the jail                     only if it was running
move every child out              retained/<jail>-<child>
park the old root                 retained/<jail>-root-<its origin snapshot>
clone the new root                zfs clone <template>@<snapshot> <jail dataset>
move every child back
start the jail                    only if it was running
```

**Nothing is destroyed.** The old root is renamed beside the children rather than destroyed, so a re-clone onto a wrong template costs one call to undo instead of a restore from backup. It is a clone, so it occupies only what the jail wrote since it was made — 352 KB on the host this was verified on, against a 372 MB template.

**Every child leaves before the root is touched.** Not an ordering preference: `zfs rename` carries a dataset's descendants with it, so parking the root first would move the children inside the parked copy, where nothing would look for them. Reversing the two steps was tried, and the next operation failed with `no dataset named .../probe6/data` — the children were simply gone from where everything expected them.

**Refusals happen before the jail is stopped.** A mistyped template name should cost an error message, not an outage. The template snapshot is checked, the jail's own dataset resolved, and the name validated, all before `service jail stop` runs.

**A failure stops, and reports.** No step is retried and nothing is undone. The response names the step that failed and lists every dataset that is no longer under the jail with where it now sits, so it can be restored with the call JD-025 already provides. Automatic recovery was rejected: an undo that fails leaves two interleaved failures in the audit log and a host in a state neither of them describes. The acceptance criterion — children in a known, reported place and never destroyed — is met by reporting, not by repair.

**The template snapshot is named in full, with no default.** Every jail on a real host is already a clone of `templates/<release>@base`, so defaulting to `@base` would re-clone a jail onto the snapshot it is already on: a no-op dressed as an upgrade.

**`confirm=` is the jail's name**, because this stops a running jail and replaces the filesystem its processes run on (JD-016).

### Rationale

The whole arrangement only pays off if a jail's state is in a child dataset, which is what JD-007 asks for and what the quota in JD-023 enforces. The measurement that makes it concrete, from the verification run:

```
jexec probe6 cat /data/marker          state-that-must-survive-the-upgrade
cat .../retained/probe6-root-base/root/marker   i-was-written-into-the-root
cat .../containers/probe6/root/marker   No such file or directory
```

The child survived. What had been written into the jail's **root** did not — it is a fresh template now, which is the point. That file is still readable in the parked copy, which is why the parked copy exists.

---

## JD-027 — Two Ways to Get a Jail, and What Builds the Templates Behind Them

**Status:** Locked — 2026-10-23

A jail is always a clone of a template (JD-007). There is one mechanism, and **two paths an operator takes through it**:

| | clone from | after it starts |
| --- | --- | --- |
| **a prepared jail** | a template with the packages already in it | it works |
| **a custom jail** | a release template — a bare FreeBSD userland | you fill it |

The second is the ordinary case today: `ottermq` and `goodiesdb` on the deployment target have no packages at all. They are empty jails that were configured after the fact, which is JD-007 stage 2 — "start the jail, and hand off to in-jail provisioning (`jexec` + `pkg`) for service-specific setup" — done by hand, and made callable by JD-016's exec endpoint.

The first is an optimisation of the second: do the provisioning **once**, snapshot it, and every jail cloned from that snapshot skips it.

### Two ways to build a prepared template

**The general one: clone a jail you configured** — the Handbook's own "Cloning a Jail as a Template" (17.4.3), made callable. Configure a jail however you like, by hand or through exec, stop it, and promote it:

```
POST /api/jails/ottermq/template  {"name": "ottermq-base"}

  zfs snapshot <jail>@base
  zfs clone    <jail>@base  templates/ottermq-base
  zfs promote  templates/ottermq-base
```

This captures whatever is in the jail, not only packages — `sysrc`, an edited configuration, an `initdb`, anything. It is how the deployment target's jails were actually built, and it is why the other path below is a shortcut rather than the answer.

**The `zfs promote` is the step that is easy to omit and expensive to omit.** Without it the template is a clone *of* the jail, so that jail can never be destroyed. Measured, before and after:

```
before promote:  containers/ottermq       <- templates/15.1-RELEASE@base
                 templates/ottermq-base   <- containers/ottermq@base
                 zfs destroy containers/ottermq
                   cannot destroy: filesystem has dependent clones -> templates/ottermq-base

after promote:   containers/ottermq       <- templates/ottermq-base@base
                 templates/ottermq-base   <- templates/15.1-RELEASE@base
                 zfs destroy containers/ottermq                     [exit 0]
```

After it the jail is a clone of the template instead, which is also the right way round: a template should outlive the jail it came from. The lineage then reads release template → this one → the jail, which is exactly JD-007's model, so the new template lists like any other with no special case anywhere.

**The jail must be stopped**, and Jail Deck refuses rather than stopping it. "Stop the jail before snapshotting so the image is consistent" is the Handbook's instruction; unlike a re-clone, nothing here *requires* the jail to be down — a snapshot of a running jail succeeds, it is just an image of a system caught mid-stride. Taking a service down is the operator's call, and it is one call they already have.

**Nothing is ever built on top of a template that already has a dataset and no `@base`.** Added 2026-10-23, when preparing a release template landed its extract stage.

A dataset holding half a userland looks exactly like one holding a whole userland — the filesystem cannot tell them apart, so JD-008's derived state machine cannot either, and both report `extracted`. Unpacking a second `base.txz` over the first would merge two trees into something nothing can describe afterwards.

So the rule that `Derive` already followed is now the rule for every path: a template with a dataset and no `@base` is a stage that stopped, it is a `409` naming itself, and the operator destroys it. That is also why a failed extract is left exactly where it stopped rather than cleaned up — the dataset is the evidence, and removing it is a decision with the operator's name on it (JD-026's stance, one domain over).

**A jail already carrying `@base` is refused.** `CreateSnapshot` is idempotent by design (JD-024), so an existing one would be silently reused — and the template would then capture whenever *that* was taken rather than the jail as it is now. The name is a template's convention; a jail wearing it is worth stopping for.

### The shortcut: packages without a jail

Jail Deck also derives one template from another, with packages, without booting anything:

```
PUT /api/templates/postgres-16  {"from": "15.1-RELEASE", "packages": ["postgresql16-server"]}

  zfs clone    templates/15.1-RELEASE@base templates/postgres-16
  pkg -c       /usr/local/jails/templates/postgres-16 install -y postgresql16-server
  zfs snapshot templates/postgres-16@base
```

**The precedent is JD-007's own stage 1**, which already has Jail Deck running `freebsd-update -b <root>` against a template that has never been started. `pkg -c` is the same shape of operation on the same kind of directory. This is not a new category of thing for Jail Deck to do.

**What it buys:** no jail, no `jail.conf.d` stanza, no networking for a temporary jail, nothing to clean up afterwards. For "a template with postgres in it", that is the whole job.

**What it cannot do, and this is the limit:** `pkg -c` installs packages. It cannot run `sysrc`, edit a configuration file, or run an `initdb`. Anything beyond installing packages belongs to the jail-based path — clone a template, create a jail on it, `exec` into it, stop it, snapshot the dataset. That path is strictly more capable, needs no new primitives beyond Jail Provisioning and exec, and is the general answer.

**An earlier draft of this record claimed the jail-based path could not work**, on the grounds that `jexec` cannot reach a template. It cannot — `jexec 15.1-RELEASE` answers `jail not found` — but that is irrelevant: the path starts a jail first, or clones one that already exists. The same draft argued the alternative would require exposing arbitrary command execution against a template root; JD-016 had already accepted exec into a running jail and called it "no more than the API already implies". Both arguments were wrong. `pkg -c` is kept as a shortcut on its own merits, not because anything else was impossible.

### What is stored: nothing

A template's whole state comes from ZFS (JD-011). `ready` is whether `@base` exists, which is what makes a template usable (JD-007). `parent` is read back from `zfs get origin`, so a derived template cannot disagree about where it came from.

**A failed install therefore needs no cleanup to be truthful.** The clone stays without its `@base` — a template that exists and is not ready, which is exactly what it is and exactly what the listing reports. A second attempt on it is refused rather than resumed: finishing it would install on top of whatever the failed attempt left, and from outside, a clean clone and a clone with half of postgres in it are indistinguishable.

### Package names

One rule: an argument beginning with a dash is refused, because `pkg` would read `-f` as an option and `install -y -f` is not the command that was asked for. No shell is involved either way — `CommandRunner` takes an argument array. Versions, origins and flavours pass through untouched. `pkg` running and refusing is a `400` carrying its own sentence, for the reason JD-023 gives.

### Consequence for the code's shape

Templates get their own bounded context, `internal/templates`, which resolves the "storage domain granularity" question `docs/SPEC.md` had open. A template is a dataset, but it is not *a dataset*: it has a readiness state and a lineage, and those are rules about templates. `internal/storage` implements the port `internal/templates` defines, as it does for `internal/jails` (JD-010).

### Rationale

The two paths are not competing mechanisms to choose between — they are the same mechanism at different times. Provision at jail creation, or provision once into a template and clone it. Jail Deck should make both reachable and should not pretend either is the only one.

`pkg -c` earns its place by being the part of that which needs nothing else to exist. Everything beyond packages waits for Jail Provisioning and exec, and when they land, the jail-based path covers what this cannot — including the case the deployment target actually has, which is jails with no packages and a configuration done by hand.

### Removing one

`DELETE /api/templates/{name}?confirm={name}` destroys the template and its snapshots, and **refuses while anything is cloned from it**, naming every one.

ZFS would refuse too — but only after being asked, and its message says "dependent clones" rather than which jails are running on them. Asking `zfs get clones` first turns a refusal into an answer. Never `zfs destroy -R`: that takes the dependent clones with it, which would make the check decorative.

A jail that should outlive its template is not stuck, and the refusal says so: `zfs promote` on the jail moves the dependency the other way, which is cloning a jail as a template run in reverse.

`confirm` is the template's name. Unlike a snapshot's, it is unambiguous on its own — a template name is unique within the pool, where `nightly` names a snapshot on every dataset that has one (JD-024).

This is also what cleans up the half-built template a failed derive leaves behind. Without it, refusing to resume one and offering no way to remove it would have left the operator reaching for `zfs destroy` by hand.

**Still to settle, in the Jail Provisioning milestone:** how a custom jail is filled through the API rather than by hand — exec (JD-016) is the mechanism, the orchestration is not designed — and how the paths are presented in the interface.


---

## JD-028 — Showing the Storage Model in the Web Interface

**Status:** Locked — 2026-10-23

Six releases' worth of storage endpoints — datasets, tags, snapshots, moves, re-clones, templates — had nothing in the interface. This is the reading half: every one of those things becomes visible before any of them becomes clickable.

### A page per jail, not an expanded row

`/jails/{name}` is a page of its own, reached by clicking the jail's name on the list. The alternatives were an expanding row and a side panel; both keep you on a list whose job is comparison, and a jail's datasets, tags and snapshots are three tables. They need the width.

A page also has an address. "Look at `/jails/ottermq`" is a thing one person can say to another, which an expanded row is not.

### One Templates page, templates and retained datasets together

`/templates` carries both. A retained dataset is not a template — it is a dataset that outlived its jail (JD-025) — but the two are the same kind of question: *what is on this host that is not a running jail?* Two pages, each with one small table, would be two clicks to answer it.

### The lineage is an indented table, not a tree widget

A template's parentage is a tree, and the obvious move is a tree control. It was not taken.

A host has a handful of templates, two or three deep. Indentation carries that. A tree widget brings expand state, collapse state, selection state and keyboard semantics, all of which would have to be right, and none of which answer a question the indentation does not. Sylve, which solves the same problems for the same kind of host, has tree views — for navigating *between nodes* and for exploring a whole pool. Jail Deck is single-host by decision (JD-003) and shows the jails' datasets only. Neither case applies here.

The row order is the lineage: parent before child, siblings by name. A template whose parent is not itself a template — cloned from somewhere outside `<pool>/jails/templates` — is appended at depth 0 rather than dropped, because a template that exists and does not appear in the list is worse than one that appears in the wrong place.

### What a clone is, is read from the host

A template's dependents arrive as dataset names. Sorting them into jails, derived templates and everything else by *reading those names* — looking for `/containers/` or `/templates/` — is the obvious implementation, and it was wrong the first time it ran: this project's own fake lays its jails out as `<pool>/jails/<name>`, with no `containers` level, and every jail landed under "other clones".

`<pool>/jails/containers` is the layout Jail Deck *creates* (JD-006, JD-021). It is not where the jails it *lists* have to be: those come from the host's own configuration, and a host that adopts Jail Deck arrives with jails already somewhere. Jail Deck stores no layout of its own (JD-011) and matches a jail to its datasets by mountpoint rather than by name precisely because of that (JD-022).

So a clone is a jail when a jail reports that dataset as its own, a template when a template does, and otherwise it is shown as the bare dataset it is. JD-021 already refused to identify the layout by dataset name — on the deployment host that would have reported a replica mounted nowhere as a provisioned system. This is the same mistake one layer up, and it reached the screen before it was caught: of everything on these pages, a name read out of a path was the only part that could be confidently wrong rather than merely unhelpful.

### Each panel fails on its own

A jail's page reads the jail and then its snapshots; a template's page reads the template and then the jails and templates it is matched against. The secondary reads are allowed to fail without taking the page down: a snapshot listing that errors costs the snapshot table, and a jail listing that errors costs the names and the links, not the page. The pages report what they could read, which is the same stance the API takes when a pool is unreadable (JD-022).

### Read before write

No destructive action is on these pages yet — no tag, no snapshot, no rollback, no retain, no destroy. Those arrive next, each with the confirmation its refusal already defines. Shipping the reading first means the confirmations can be built against pages that already show what is about to be changed.

---

## JD-029 — Acting on the Storage Model from the Interface

**Status:** Locked — 2026-10-23

JD-028 made the storage model visible. This is how it is changed: what gets a form, what gets a confirmation, and what the interface is allowed to decide on its own.

### A form where the thing is, a dialog only for what cannot be undone

Setting a tag, creating a child dataset and retaining one all open a form **in place** — under the section header, or in a row beneath the dataset. None of them destroys anything: a tag is a property, a new dataset is new, and a retain is `zfs rename -u` plus a remount with nothing removed (JD-025). A modal for each would be ceremony, and ceremony everywhere is ceremony nowhere.

The modal is kept for what a second call cannot take back. It replaces the browser's `confirm()`, which `docs/UI.md` had left open as a question and which could not have carried the rest of this section.

### A typed confirmation is the API's requirement, shown

`DELETE` and `rollback` will not act without `confirm=<dataset>@<snapshot>` spelled out in full (JD-024), and a template will not be removed without `confirm=<name>` (JD-027). The dialog asks for exactly that string and its button stays disabled until it matches.

This is deliberately **not** an invention of the interface. The same ceremony exists for anyone using `curl`, for the same reason — `nightly` names a snapshot on every dataset that has one, so a short name is not an answer to "which one". A client that made the typing optional would be offering a shortcut the API does not have.

### Every write is followed by a read

Each action refetches the jail when it finishes, whichever way it finished. The server reads ZFS rather than remembering what it was told (JD-011), so a refetch is the only answer that cannot disagree with the host — and a command that failed can still have changed something, which is exactly when a stale screen is dangerous.

That costs a request per action. The alternative is patching local state from the response and being wrong the first time two things change at once.

### The interface validates nothing the server validates

A property name without a colon, a dataset name with a slash, a `recordsize` of 7K: all of them go to the server and the server's own sentence comes back. `zfs` answers `recordsize=7K` with "must be power of 2 from 512B to 16M", which is better than anything this side would have written, and JD-012 already decided that sentence reaches the client.

The forms carry the rules as *hints* — "the name has to contain a colon", "one level only" — because an operator should know before typing. A hint is not a check, and when the two could disagree only one of them is talking to ZFS.

### What a refusal looks like

A 409 from these endpoints is not a sentence: the body carries the structure that explains it, which is the whole reason the API answers that way. The client keeps the decoded body on its error type and renders the explanation. Showing "Conflict" would throw away the part the API went out of its way to provide.

### A refusal is an answer, and it is shown where the row is

The snapshot endpoints refuse with `409` and a body that names what stood in the way — the newer snapshots, the clones, the holds (JD-024). Nothing ran, so it is not a failure; the client returns it as a result rather than throwing, and renders it in the warning colour under the row it is about, not the danger colour. Red is reserved for what did go wrong.

### A refused rollback is offered back, once

`destroy_newer=true` is the one refusal this API lets a client accept. The ladder is:

1. **Roll back** — the dialog explains what a rollback discards and asks for the typed name.
2. The server refuses, **naming the newer snapshots**. That list is the reason the first attempt is worth making: a client that computed the set itself would be second-guessing the transaction-group ordering that decides it.
3. **Destroy them and roll back** — a second dialog, carrying the list, with no typing. The name was already typed for this operation and nothing about the target changed; what is new is the list, and that is what the dialog shows.

Clones and holds get no such button, because nothing in the API accepts them. A hold exists to say "not this one", and taking a clone with its origin needs `zfs destroy -R`, which Jail Deck never passes.

### A recursive destroy names what it takes, first

Destroying a snapshot of the jail's **own** dataset is recursive: every snapshot of that name under the jail goes with it. The confirmation lists them before anything runs, computed from the snapshot list already on screen — the same set the server computes with `namesWithShort`.

A snapshot on a **child** dataset is destroyed through the child's own route and takes only itself. Which route a row uses is therefore decided by which dataset the row names, and the confirmation says what that means.

### A template snapshot is chosen, not typed

Re-cloning a jail's root takes the full `dataset@snapshot`, with no default — every jail is already a clone of some template's `@base`, so defaulting to one would be a no-op dressed as an upgrade (JD-026). But a string nobody can remember is not a choice either, so the form offers the **ready** templates and sends the snapshot each one names.

Only the ready ones: without its `@base` snapshot there is nothing to clone (JD-007). When none is ready the button is disabled and says why, which is the one place a hint becomes a check — there is no request that could succeed.

### A re-clone reports where it came from, not what it replaced

`Reclone` carries both: `to` is the template snapshot the new root was cloned from, `from` is what the root was a clone of before. An early version of this page printed `from` as "re-cloned from", which described the upgrade as the thing it replaced — on a jail whose template had just changed, it read as though nothing had happened.

A failure is rendered differently from every other error on these pages, because it is the only record of where the jail's datasets went: it names the step that stopped, lists each dataset and where it now sits, and says that a restore brings it back. Nothing is retried and nothing is undone (JD-026), so this message is the recovery procedure.

### Removing a template from its own page leaves no page

A successful removal on `/templates/{name}` navigates back to the list, because the thing the page was about is gone. A refusal stays, rendered against the dependents the page already lists — and if the two ever disagree, the server is the one that just read ZFS.

### What is not here

A jail's **own** dataset can be read but not written. Its native properties show beside it like any other dataset's, and there is no Properties button, because `PUT /api/jails/{name}/datasets/{child}` writes to a child and there is no route to the dataset the jail runs from. Offering the form anyway would be offering a request that cannot be made.

*(Until [#55](https://github.com/ottermq/jaildeck/issues/55) the properties were not reported at all, so no dataset could be edited from the page. That gap is closed; this narrower one is what is left of it.)*

---

## JD-030 — Creating and Destroying a Jail

**Status:** Locked — 2026-10-24

JD-005 decided that lifecycle goes through `service jail`. JD-007 decided that a jail is a clone of a template's `@base`. This is the order those steps run in, which package owns each one, and what happens when the middle of it fails.

Everything measured here was measured on isengard, 15.1-RELEASE-p5, on 2026-10-24.

### The jail is configured by a file of its own

`/etc/jail.conf.d/<name>.conf`, rendered with `text/template`. Jail Deck does not create or write `/etc/jail.conf`.

`rc.d/jail` reads a per-jail file directly as long as `/etc/jail.conf` carries no `.include` of the directory — and if it does carry one, it prefers the shared file instead, so that a jail is never defined twice. A tool that wrote the shared file would be rewriting something that belongs to the operator, on a host that may already have jails in it. One file per jail is also one file to delete.

### Autostart is membership of `jail_list`

`sysrc jail_list+=<name>` to enable it, `sysrc jail_list-=<name>` to disable it. Both are idempotent: adding a name twice and removing one that was never there each change nothing and exit 0.

The alternative is an `/etc/jail.conf` holding `.include "/etc/jail.conf.d/*.conf";` with `jail_list` left empty, which makes `service jail start` start everything in the directory. It is rejected because it removes the distinction: every jail that exists would boot, and "this jail exists but should not start" becomes inexpressible. Autostart is a property of a jail, and `jail_list` is where FreeBSD keeps it.

The cost accepted is that Jail Deck writes to `/etc/rc.conf`. It does so through `sysrc` rather than by editing the file, so the operator's comments and ordering survive.

### `service jail start` exits 0 whether or not the jail started

`rc.d/jail` prints `jail(8)`'s error and returns success anyway. Measured for a jail that failed to start, and for one that was already running — both print a message and both exit 0. `jail(8)` run directly exits 1; the exit status is lost in between.

So a jail is started and then **confirmed with `jls -j <name>`**. The exit code is not evidence, and neither is the absence of output.

This is the second tool in this project whose exit status does not answer the question being asked of it; `freebsd-update fetch install` was the first. Both were found by measuring rather than by reading, and the lesson is recorded here rather than in a comment: when a step's success matters, Jail Deck reads the state back.

### A failed start leaves the epair behind, and only Jail Deck will clean it up

When a start fails after `exec.prestart` has already run, `jail(8)` does **not** run `exec.poststop`. The epair survives, still a member of the bridge. This holds whether `exec.start` failed or `prestart` itself failed partway through.

Nothing else will take it away afterwards. `service jail stop <name>` does nothing and `jail -r <name>` answers `not found`, both for the same reason: the jail does not exist, so there is nothing to remove and the hook never runs. With a per-jail epair name the orphan then blocks every retry at the stanza's first line, `ifconfig epair<N> create` → `already exists`.

The resolution keeps both halves where they belong:

- **The stanza keeps `exec.prestart` and `exec.poststop`.** An operator who never runs Jail Deck gets a jail that starts and stops correctly, including its networking. That is the "integrate, do not replace" principle, and a generated file that only works when the generator is present would quietly break it.
- **Jail Deck adds the step only it can take.** After a start it could not confirm, it destroys the epair that stanza would have created. *Built 2026-10-24 and exercised end to end: a create whose `exec.start` failed on an unreachable gateway reported `failed_at: start` with the failing command in the message, and left no interface behind.*

The orphan is found by the description the stanza writes, `descr jail:<name>`, not by the interface name alone. A sweep that matched on name could take an interface belonging to something else on the host.

The cleanup is itself a command that can fail, and when it does the orphan is **named in the error** rather than swallowed. A leaked epair someone has been told about is a minute's work; a silent one is a jail that will never start again and no clue as to why.

### Destroy stops, unconfigures, and then lets ZFS have the last word

In order: stop the jail, remove it from `jail_list`, delete its configuration file, destroy the dataset.

Measured: `devfs` is unmounted when the jail stops, and `zfs destroy` then succeeds immediately with no busy error. Measured also: `zfs destroy` *while* the jail runs exits 1 with `pool or dataset is busy`.

That refusal is kept as the last line of defence rather than replaced by a check of Jail Deck's own. A check reads the state and then acts on what it read; the mount is held for as long as the jail is up. Only one of those can lose a race.

Destruction takes `DELETE /api/jails/{name}?confirm=<name>` — the same typed confirmation JD-024 asks for before a snapshot goes and JD-027 before a template does, for the same reason.

A jail whose dataset has snapshots or clones is **refused**, with the dependents named, as JD-024 already refuses. `zfs destroy -R` is never passed.

Two details settled while building it, 2026-10-24:

- **`-r` only when the jail has children.** A jail's child datasets go with it (JD-007), and that needs `-r`. A jail with none is destroyed without it, so that a snapshot taken between the check and the destroy makes ZFS refuse rather than being swept up silently. The check is not the guard; it is the explanation given before the guard runs.

  *Changed 2026-11-23 (#288): never `-r`.* The children are destroyed one at a time, deepest first, then the root, each with a bare `zfs destroy`. `-r` on a jail with children swept up a snapshot taken after the check, unreported, which is exactly what the rule above keeps from happening to a jail without them. A bare destroy refuses a dataset with a snapshot and not one with a bookmark (measured on 15.1), so a replicated jail is still destroyed. A refusal part way leaves the children already gone gone, and `taken` names exactly those.
- **A jail with no file of its own in `jail.conf.d` is refused.** Its block is in `/etc/jail.conf`, which belongs to the operator and which Jail Deck never writes — so Jail Deck also cannot take the jail out of it. Destroying the dataset anyway would leave the jail still declared, still listed, and pointing at a path that no longer exists. Refusing names the file instead.

### Orchestration lives in `jails`; the primitives stay in `storage`

The `jails` context owns the order of the steps, because the order is a rule about jails: confirm the template's `@base`, clone it, render the configuration, set autostart, start, confirm. Cloning a snapshot, creating a child dataset and destroying a root belong to `storage`, reached through ports that `jails` defines — the direction JD-010 set, and the one `storage.JailSource` already implements for the storage writes.

The alternative, a single `storage` method that creates a jail end to end, would put the knowledge that a jail is "clone, then configure, then start" inside the package whose subject is datasets.

### A half-created jail is reported, not rolled back

If the configuration write fails after the clone succeeded, the clone stays. The response names the step that stopped and what exists, and nothing is undone — the same position JD-026 takes for a re-clone, and for the same reason: an automatic rollback is a second destructive operation running at the moment least is known about the state.

The epair is the one exception, and it is an exception precisely because it is not recoverable state. Everything else a half-created jail leaves behind can be looked at, kept or removed deliberately. A leftover epair can only block the retry.

---

## Decision Policy

Once a decision is marked as **Locked**, it should not be revisited without a clear technical or product justification. Architectural evolution is expected, but changes should be deliberate and documented rather than occurring through incremental drift.

---

## JD-031 — Metrics: Where the Numbers Come From, and What Is Not Kept

**Status:** Locked — 2026-10-24. Measured on isengard, 15.1-RELEASE-p5.

`GET /api/metrics` answers the host and every jail in one request: load average, CPU, memory and pools for the host; CPU, memory and process count per jail.

**One request, because the dashboard is one page.** Per-jail usage costs **one `rctl -u` per jail** — measured: `rctl -u jail:` is refused with "Invalid argument", and there is no form that reports every subject at once. That cost is the reason usage is *not* folded into `GET /api/jails`: a listing is the page an operator opens to start a jail, and making it run a command per jail would make the cheap page pay for the expensive one.

### Per-jail: rctl where it is on, ps where it is not

The roadmap asked for a `ps` fallback where `kern.racct.enable` is off and left open whether one could be trusted. It can, and the measurement is the reason:

| jail | `rctl` memoryuse | sum of `ps -o rss` | processes |
| --- | --- | --- | --- |
| postgres | 290 263 040 | 290 476 032 | 13 / 13 |
| ottermq | 20 684 800 | 20 979 712 | 6 / 6 |
| goodiesdb | 12 197 888 | 12 263 424 | 4 / 4 |

Within 1%, and the process counts identical. They are not two opinions about memory that happen to be close: racct's `memoryuse` **is** the sum of the same per-process resident sizes, so the two differ only by the moment each was sampled. A fallback that reads the same quantity another way is worth having; one that reads a different quantity and calls it the same name would not be.

**The response says which source it used**, because the two are not equally complete. `rctl` additionally gives `vmemoryuse`, `openfiles`, `cputime`, swap and the I/O counters; `ps` gives CPU, memory and a process count and nothing else. A consumer that needs the rest can read `source` and know why it is absent rather than guess.

**`rctl -u` answers for a name no jail has, with every field zero and exit 0.** So the jail listing is what says which jails exist, and `rctl` is only ever asked about a name that came from it. A metrics endpoint that trusted `rctl` alone would report a typo as a jail with no usage.

### Host CPU is a rate, and a rate needs two readings

`kern.cp_time` is five cumulative tick counters. There is no kernel-maintained host CPU percentage — `vm.loadavg` is load, not utilisation — so a percentage exists only between two readings.

Three ways to get one, and the costs:

| | |
| --- | --- |
| Sleep inside the request | A second of latency on every poll, to measure a second that has already passed |
| Background sampler with a retention window | The in-memory database JD-011 refuses, and a restart silently changes what the numbers mean |
| **Keep the previous reading and report the delta** | One sample's worth of memory, and the first call after a restart has no percentage to report |

The third. The response carries the raw counters **and** `cpu.over_seconds` — the window the percentage was actually measured over — so a reading taken five seconds after the last one and one taken five minutes after are told apart by the consumer rather than averaged into the same word. On the first call after a restart the percentage is absent, not zero.

This is the same position JD-008 took for a template's `running`: one thing cannot be derived from a single look at the system, it is held in memory, and losing it on a restart is the truthful outcome rather than a limitation.

**Per-jail CPU needs none of this.** racct maintains `pcpu` as a decaying average per subject, so it is a number the kernel already has — which is why the host reports a percentage only after two polls while a jail reports one immediately. The asymmetry is the kernel's, not an inconsistency to be smoothed over.

### What is reported, and what is left out

- **Memory** is the page counters — free, active, inactive, wired — times the page size, against `hw.physmem`. Reported as a breakdown rather than one "used" figure, because **wired is mostly ZFS ARC on a host like this** and a single number would read as pressure that is not there. `v_cache_count` exists and is always 0 on this release; it is not reported.
  - **Held, the ARC and laundry, added 2026-11-17 (#224).** The dashboard's headline was physical − free, which counted the ARC and inactive pages as used. Measured on a 128 GiB host a day after a reboot: 26.7 GiB "used", of which 14.3 GiB inactive and 5.1 GiB ARC, with the ARC allowed to grow to 126.9 GiB. The headline is now **held**, physical − free − inactive − ARC, computed by the service so the API and the dashboard agree. Inactive pages are clean and reclaimed without I/O, and ZFS shrinks the ARC under pressure; laundry, dirty pages waiting to be written, stays in held. Held is not a lower bound on what can be reclaimed, because the kernel and ZFS metadata hold memory outside the ARC; it only stops a cache from reading as use. The ARC (`kstat.zfs.misc.arcstats.size`, and `c_max` for its ceiling) is absent on a host without the ZFS module, never 0. On `/metrics`, held is a gauge of its own and not a `state`, because it is derived from the others.
- **Pools** come from `zpool list -Hp` in exact bytes, as everything else in this API does (JD-022).
- **No disk I/O for the host**, and no network counters. Neither is in the stated scope, and `/metrics` for Prometheus is where a consumer who wants the long tail should be served.
- **Nothing is stored.** There is no history, no retention and no sampler goroutine: a chart over time is Prometheus's job, which is what the `/metrics` endpoint is for (JD-011).

### Rationale

The whole of this is derived state read on request, which is what JD-011 asks for, with exactly one exception argued above. The alternative — a sampler keeping a window of readings — would make Jail Deck own durable-ish state about something that can be re-read at any moment, and would answer "what was the CPU five minutes ago?" badly where Prometheus answers it well.

---

## JD-032 — Disk Health: What Is Reported, and What Is Not Judged

**Status:** Locked — 2026-10-25. Measured on isengard and rohan, 15.1-RELEASE-p5 and -p2.

`GET /api/metrics` reports every disk `smartctl --scan` finds, with the drive's own verdict, the attributes smartctl flags, and which pool the disk belongs to.

### Why this exists at all

ZFS reports **pool** health. An operator needs **disk** health, and on the night this was decided the two disagreed for five days: `zpool status` said `backup ONLINE, no known data errors` while one of that mirror's two members had been reporting a failed SMART attribute since Oct 20, to a console nobody reads. The dashboard shipped hours earlier said `ONLINE` too, and was right to. A pool is healthy until a disk actually fails; the question "is a disk about to fail?" is a different question and nothing in Jail Deck could answer it.

### No health score. None.

`isengard`'s `ada3` is, simultaneously and truthfully:

- `"passed": true` on the drive's own overall assessment
- `"when_failed": "now"` on attribute 184, End-to-End_Error, value 91 against a threshold of 99
- zero reallocated sectors, zero pending, zero offline uncorrectable
- passing an extended self-test that completed without error at 19,149 hours
- carrying 1641 UDMA CRC errors, which is a cable fault rather than a platter one
- having once reached 71°C

No single number describes that drive. A grade, a percentage or a traffic light would be wrong in one direction or the other, and an operator who trusted it would either ignore a real warning or replace a working disk. So Jail Deck reports what smartctl says and does not add an opinion — the same position JD-012 takes about validating what the host already validates, and JD-023 about re-implementing `zfs`'s rules.

**`when_failed` is smartctl's own judgment** — `"now"`, `"past"` or empty — and it is reported as given rather than re-derived from value against threshold. Deriving it would be a second opinion that can disagree with the first.

**Raw values are reported as the strings smartctl prints, never as numbers to reason about.** Seagate's `Raw_Read_Error_Rate` raw value on `ada3` is `200021688`, which is not a count of anything: vendors encode several fields into that integer. A tool that showed it as "200 million read errors" would be lying, and one that did arithmetic on it would be lying twice.

### The scan list is not a list of disks

Measured on isengard, where `smartctl --scan` returns eight entries for five devices:

| entry | exit | what it is |
| --- | --- | --- |
| `ada0`–`ada3` `-d atacam` | `0`, and `32` for `ada3` | the four disks |
| `nvme0` `-d nvme` | `0` | the NVMe |
| `nda0` `-d scsi` | **`2`** | the **same NVMe** under another driver, and it cannot be opened that way |
| `cd0` `-d atacam` | **`4`** | a DVD drive |
| `ses0` `-d atacam` | **`2`** | an enclosure |

So the duplicate resolves itself, and the rule is: **the device that answers is the device to report.** An entry whose output carries no `smart_status` is not a disk Jail Deck has anything to say about, and is left out.

### Amended 2026-10-25, while writing the test

The rule above decides *which* devices to report. It does not decide what to **call** them, and that turned out to be the harder half.

`zroot` stands on `nda0`. `smartctl` refuses `/dev/nda0` outright — *"NVMe controller controller/namespace ids must begin with `/dev/nvme`"*, including under `-d nvme`, which was measured rather than assumed — and answers only as `/dev/nvme0`. So the single disk holding the root pool is the single disk that nothing joins to its pool by name. Reporting it as `nvme0` would also be reporting it under a name that `zpool status`, `gpart` and the operator never use.

Guessing that `nvmeN` is `ndaN` would be a convention, not a fact, and JD-032 does not trade in conventions. `geom disk list` supplies the fact: base system, no privilege, and it prints the kernel's name beside the drive's serial — the same serial `smartctl` prints.

**The join is by name first, by serial second**, and each host proves one half:

- **by serial** for `isengard`'s NVMe, where nothing matches by name;
- **by name** for `rohan`'s `da0`, a bare drive in a USB enclosure where the two sources report *different* serials: `geom` gives the enclosure's and `smartctl` the drive's own. A serial-first rule would fail to place a disk whose name already matched.

Neither host has a disk whose smartctl serial is another disk's `geom` ident, so nothing captured says which lookup should win when they point at different disks. The order is a judgment — a name is identity, a matching string is evidence — and the test that fixes it says it is constructed.

Where the two names differ, `smart_path` carries the one smartctl needs, because an operator told "`nda0` is failing" who reaches for `smartctl -a /dev/nda0` gets a message about namespace ids instead of an answer.

This also corrects a claim made above before the code existed: that deduplicating by serial "would wrongly collapse two identical drives from the same batch". It would not — two drives from one batch share a model and never a serial. The serial is exactly the right key, and it is now what collapses the duplicate when both drivers answer. The exit status alone was enough only because, on this host, one of the two does not.

**Exit status is information, not failure.** `ada3` exits `32` — bit 5, "an attribute has been below threshold in the past" — on a completely successful read. An adapter that treated non-zero as an error would report nothing about the one disk that matters. The same dialect translation the adapter already makes for `rctl -r`, `sysctl`'s unknown oid, `ps`'s invalid jail id and `zpool list` on a host without ZFS.

### Disks with no pool are reported

A spare, a scratch disk, a disk being wiped: each can fail, and an operator watching disks wants all of them. `pool` is simply empty for those. The alternative — reporting only what the pools stand on — would answer a narrower question than the one being asked.

### The part that is Jail Deck's

Neither tool answers the operator's real question alone. `smartctl` cannot say which pool a failing disk holds up; `zpool status` cannot say the disk is failing. Joining them is the whole feature:

```
gpt/backup1  ->  ada3p1  ->  ada3  ->  184 End-to-End_Error, failing now
```

That took three commands and a `glabel status` to work out by hand. It is one field in the response.

A pool names its members however it was created — `isengard`'s `backup` says `gpt/backup1` and its `tank` says `ada0p4` — so resolving a GEOM label and stripping a partition are both ordinary paths rather than one being a special case. Anything that resolves to no device at all (`mirror-0`, `indirect-1`, a file-backed vdev) is ignored without the join having to enumerate what a vdev type can be called.

**Model and serial are reported**, because the operator's next question after "which disk is failing" is "which one do I unplug", and on a four-disk box that otherwise means powering down to read labels.

### Read-only, always

Jail Deck never starts a self-test. `smartctl -t long` takes hours and costs real I/O on a live host, and choosing when to pay that is an operator's decision, not an API's. The **self-test log is read**, because "the drive scanned itself three days ago and found nothing" was the single most reassuring fact on the night this was written, and it comes free in the same call.

### smartmontools is a package, not base

`sysutils/smartmontools`, at `/usr/local/sbin/smartctl`. A host without it reports no disks and says why, rather than failing the request — the position JD-021 takes for an unreadable pool and JD-011 takes generally. The rest of the metrics report is unaffected.

### NVMe is a different drive, and is reported as one

There is no attribute table. `nvme_smart_health_information_log` carries `critical_warning`, `percentage_used`, `available_spare` and `media_errors`, and a non-zero `critical_warning` is the equivalent of a failed attribute. Reporting an NVMe as though it had ATA attributes would be inventing data; reporting it with its own fields and none of theirs is the honest shape.

### Rationale

The whole of this is read on request and stored nowhere, like every other metric (JD-011, JD-031). Alerting is deliberately absent: Jail Deck reports, and something that already knows how to wake people decides to. The Prometheus endpoint is the path for that.

---

## JD-033 — The Prometheus Endpoint: Auth, Units and Names

**Status:** Locked — 2026-10-25. Measured on isengard, 15.1-RELEASE-p5, against Prometheus 3.15.1.

`GET /metrics` serves the same report as `GET /api/metrics` in Prometheus exposition format, behind the same authentication as every other endpoint. It answers the open question carried since 2026-10-21: **it shares the API's auth and does not bind a listener of its own.**

### Why not an unauthenticated loopback port

This was the obvious answer — it is what `node_exporter` does, and binding `127.0.0.1` feels like a boundary. On FreeBSD with jails, it is not one. Measured on isengard, where Jail Deck listens on `127.0.0.1:8888`:

| jail | `ip4` | reaching the host's `127.0.0.1:8888` |
| --- | --- | --- |
| `postgres` | `disable`, with its own address | connection refused |
| `ottermq` | `inherit`, no address of its own | **served Jail Deck's page** |

A jail configured with `ip4=inherit` — which is what a jail without an address gets, and two of the three jails on that host — shares the host's network stack *including its loopback*. An unauthenticated metrics port would publish the host's memory, every jail's resource usage and every disk's serial number to any jail on the box, including ones Jail Deck itself created.

So the loopback is not a boundary here, and "it is only on localhost" is not an argument on this platform. The endpoint is authenticated.

### Why not a Unix socket only

Jail Deck already has a socket listener (JD-002), mode 0660 with an optional group, and a jail cannot reach a host socket outside its root. File permissions are the more FreeBSD-shaped answer and were seriously considered.

The blocker is the scraper. Prometheus only learned to scrape a Unix socket in **v3.15.0, released 2026-09-25** — one month before this was written ([#12024](https://github.com/prometheus/prometheus/issues/12024), [#18091](https://github.com/prometheus/prometheus/pull/18091)). A socket-only endpoint is unscrapeable by any older Prometheus without `socat` or nginx in front of it, which is a bridge the operator has to run and keep running.

So the socket is not the *only* path — but it costs nothing to keep. The socket serves the same mux, so `/metrics` is already reachable over it, and an operator on 3.15.0 or newer can scrape it. Both work; neither is special-cased.

**Corrected 2026-10-25, by scraping it.** This record first said the socket could be scraped *without* a token. It cannot, and the mistake was reading JD-002 carelessly: the socket's `0660` group is a first access check and explicitly **not the only one**, because `RequireAuth` runs on that listener exactly as on TCP. Measured: `curl --unix-socket … /metrics` with no token is `401`, and `200` with one. The scrape config needs `credentials_file` either way, which makes the two paths more alike rather than less.

Two more things only a real scrape could say:

- The socket path goes in the `__unix_socket__` **label**, not in `targets` — `promtool check config` rejects a path there with *“is not a valid hostname”*. The address stays an ordinary `host:port` that nothing dials.
- **FreeBSD packages two Prometheus versions under different names.** `pkg install prometheus` gets **2.55.1**, which predates socket scraping entirely; **3.15.0 is the `prometheus3` package.** An operator who installs the obvious one cannot scrape a socket at all, which is the strongest form of the argument above for not making it the only path.

### The token is the same token

`jaildeck token add prometheus` produces a bearer token, and Prometheus scrapes with `authorization.credentials_file`. No second credential system, no second store, no anonymous mode behind a setting whose wrong value is the leak measured above. A scraper is an automation client, and JD-003 already decided what automation clients present.

```yaml
scrape_configs:
  - job_name: jaildeck
    static_configs:
      - targets: ['isengard:8888']
    authorization:
      credentials_file: /usr/local/etc/jaildeck.token
```

### `kern.cp_time` is in `stathz`, not `hz`

Measured, because the obvious reading is wrong. `kern.clockrate` on isengard:

```
{ hz = 1000, tick = 1000, profhz = 8128, stathz = 127 }
```

Over two seconds the five `kern.cp_time` counters advanced 3995 ticks across 16 CPUs — 125 per second per CPU, which is `stathz`, not `hz`. An implementation that divided by `hz` would report CPU seconds **eight times too small**, and nothing about the number would look wrong.

So `/metrics` exposes `jaildeck_host_cpu_seconds_total` converted with `stathz`, and `kern.clockrate` is read for it. Where `stathz` is zero — permitted, and it means the statistics clock is the main one — `hz` is used instead.

This exposed a real gap in JD-031's JSON as well: it hands out `cpu.ticks` and never says what a tick is, leaving every consumer to make the same wrong guess. `cpu.ticks_per_second` is now part of the response.

### Units and names

Prometheus conventions win over matching the JSON field names, because the audience is different: a scraper's user writes `rate()` and expects base units.

- **bytes**, not the API's already-exact byte counts renamed — those match already
- **seconds** for anything the drive or kernel reports in hours or ticks. Both conversions are exact (`×3600`, `÷stathz`), so nothing is invented
- **ratios** 0–1 rather than percentages, for pool capacity and NVMe spare
- `_total` on counters, and only on counters
- `_info` metrics carrying identity as labels with a value of `1` — the disk's model and serial, the build version. Labels, not metric names, because they change and metric names should not

**A jail's CPU is `jaildeck_jail_cpu_cores`**, not `pcpu`. The API reports percent of *one* core, so a jail on two whole cores reads 200, which JD-031 already found to be the confusing unit next to anything else. `cores` is the natural unit and the dashboard already says it. Where `rctl` is the source there is also `jaildeck_jail_cpu_seconds_total`, a genuine cumulative counter — a different quantity, not the same one renamed, and absent where `ps` is the source rather than zero.

### What is deliberately not here

**No alerting, no thresholds, no `up`-style verdict on a disk.** Jail Deck reports; Prometheus and Alertmanager already know how to wake someone, and this endpoint exists so that they can. A `jaildeck_disk_failing_attributes` of `1` is the fact; deciding it is worth a phone call at 3am is the operator's, expressed in a rule file that Jail Deck never sees. The same position JD-032 takes against a health score, for the same reason.

**No history, no sampler.** Unchanged from JD-011 and JD-031: the scraper holds the history, which is the entire argument for having this endpoint rather than a database.

### Settled against a real Prometheus

Verified on isengard, 2026-10-25, against `prometheus3-3.15.0` scraping a build of this branch running beside the live service:

- `promtool check metrics` on the live body: **exit 0**, no complaints. That is Prometheus's own parser *and* its naming linter, not a parser of ours.
- Both scrape jobs — TCP with a bearer token, and the Unix socket — report `health: "up"` with an empty `lastError`. 218 `jaildeck_*` series landed.
- `jaildeck_disk_failing_attributes > 0` selects exactly `ada3`, the drive this host has been complaining about since 20 October, while `jaildeck_disk_passed{device="ada3"}` is `1`. The disagreement JD-032 exists to preserve is queryable, which was the point.
- The `stathz` conversion checks out against physical reality rather than against itself: idle divided by `stathz` is 6,192,862 CPU-seconds against 6,203,520 of capacity for a 16-CPU host up 4 days 11:42 — 99.8% idle, which is what this host is. Dividing by `hz` would have claimed it was 87% busy for four days.

---

## JD-034 — Firewall Visibility: What Is Read, and What Is Not Trusted

**Status:** Locked — 2026-10-25. Measured on the VM, 15.1-RELEASE-p3, with a test ruleset loaded and removed again (`capture-pf-induced.sh`); checked against isengard and rohan, 15.1-RELEASE-p5 and -p2.

Phase 1 of JD-020, built: a `firewall` domain whose port has **no method that writes**. `GET /api/firewall` answers PF's state, its counters, the loaded rules with their counters, the NAT rules, every anchor with its own rules, and the tables. `GET /api/firewall/tables/{name}` answers one table's addresses. `GET /api/firewall/log` answers the most recent pflog lines.

### Three states, and none of them is an error

| state | what `pfctl` says | what the API says |
| --- | --- | --- |
| **not loaded** | `/dev/pf: No such file or directory`, exit 1, on every command | `"state": "not_loaded"`, `200`, nothing else to show |
| **disabled** | `Status: Disabled for …`, rules still listed, counters zero | `"state": "disabled"`, rules shown, and the interface says plainly that they are not being applied |
| **enabled** | `Status: Enabled for …` | `"state": "enabled"` |

**Not loaded is the common case.** Neither isengard nor rohan has PF loaded. On the hosts this project actually runs on, the view's first job is saying so without looking broken.

**pfctl's duration is not what it looks like.** `Status: Disabled for 0 days 00:21:19` was measured on a PF loaded 41 seconds earlier and never enabled — 21 minutes is the VM's uptime. The clock restarts at every `pfctl -e` and `pfctl -d` (measured: 3 seconds after an enable, 2 after the following disable), so it means "since PF was last switched on or off, **or since boot if it never has been**". It is reported as `for_seconds` with that meaning stated, and the interface says it in those words rather than "disabled for 21 minutes".

**Disabled with a ruleset is the case most worth showing.** A policy is loaded and doing nothing — the state of an operator who loaded `pf.conf` and forgot `pf_enable`. The rules look exactly as they would if they were enforced, so the state is reported first and the interface does not let it be missed.

### What JD-020's command list missed

- **`-s rules` does not show NAT.** Measured: a loaded `nat` rule appears under `-s nat` and nowhere in `-s rules`. A view built on JD-020's list would hide every translation rule, so `-s nat` is read too.
- **An anchor's rules are not in the main listing.** `-s rules` shows `anchor "jaildeck/*" all` and stops. `-s Anchors` lists every anchor flat — wildcard parents and inline anchors included — and each is read with `-a <anchor> -s rules` and `-a <anchor> -s nat`. One call per anchor per kind; anchors are few.

### What is not trusted

- **`-s Tables -vv`'s statistics.** On 15.1 it reports `Addresses: 1` for a table holding three entries and `References: Rules: 0` for a table a rule uses, while `-s rules -vv` reads `<table:3>` for the same table. Its flags (`p` persist, `a` active, `r` referenced and the rest, from `-s Tables -v`) agree with everything else and are reported. **Its counts are not**, and nothing is shown in their place: a table's addresses are read with `-T show` when that table is opened, which is also where a count is honest. The summary does not read every table's contents to count them, because a blocklist table can hold a hundred thousand entries.
- **The exit status, alone.** A nonexistent anchor is **exit 0** with `pfctl: Anchor does not exist.` on stderr; a nonexistent table is **exit 255**. Anchors are only ever read by names `-s Anchors` just returned, and the stderr message is checked anyway.
- **stderr, alone.** Every `-v` call prints `No ALTQ support in kernel` to stderr with exit 0. A reader that treats stderr as failure would fail on every host without ALTQ. That one notice is expected and ignored; anything else on stderr with exit 0 is reported, not swallowed.

### A rule is reported as `pfctl` prints it

The rule text is pfctl's own rendering — normalised by pfctl (`port = ssh`, `flags S/SA keep state` added where it applies), and **not re-parsed**. Re-implementing PF's grammar to restate a rule would be a second opinion that can disagree with the first: JD-032's position on SMART, JD-023's on `zfs`. Only what has to be a number is parsed — the counters in the brackets, the rule number `@N` from `-vv`, and the `Last Active Time` where there is one. The action (`pass`, `block`, `match`, `anchor`, `nat` …) is the first word and nothing more clever, for the interface to colour by.

`-vv` rather than `-v`, because pflog refers to rules by that number and nothing else prints it.

### pflog: the honest version of "recent"

Read with `tcpdump -n -e -tttt -r <file>`, where the file is `pflog_logfile` from `rc.conf` (default `/var/log/pflog`). Four things the response says rather than leaves to be discovered:

- **It lags.** `pflogd` buffers and flushes every 60 seconds by default, or on `SIGALRM`. Measured: the file was empty straight after the logged packets and had them after a flush. **Jail Deck does not send that signal.** It would make the view fresher, and it is still a signal to a daemon Jail Deck does not own; phase 1 changes nothing on the host. The response says the lines may be up to the flush delay behind.
- **`log` records the packet that creates a state**, not the traffic. Six packets matched a logged rule and one line was logged. A rule whose counters say thousands with one log line is not a contradiction.
- **An anchor is named by its last component.** A rule inside `jaildeck/web` logs as `rule 5.web.1/0`. Two anchors called `a/web` and `b/web` cannot be told apart from the log, so the line is reported with what it says, and the main rule number (`5`, which *is* unambiguous) is how the interface finds the anchor.
- **`-tttt`, not `-ttt`.** `-ttt` is the time since the previous packet, so the first line of every read is `00:00:00`. Found in the first capture.

**The tail is read honestly or not at all.** `/var/log/pflog` is rotated at 1000 KB by `/etc/newsyslog.conf.d/pf.conf` on all three hosts, so tcpdump's text is about the same size — larger than the 1 MiB the runner keeps by default, and **the runner keeps the beginning**: the oldest lines. So the log is read with a larger cap sized to the rotation, the last lines are kept in Go, and if the output is still cut short the response says the log could not be read to its end **and shows no lines**. Showing the oldest lines under the word "recent" would be worse than showing none.

### Read-only, by construction

The port has no method that could write, and the adapter is tested for it: every command any firewall test causes the adapter to run is checked for `-f`, `-F`, `-e`, `-d`, `-k`, `-K`, and `-T` with anything but `show`. A write path is phase 2 (JD-020), and it will need a new port method, a decision record and a reason — not a flag added to an existing call.

---

## JD-035 — Listing Virtual Machines: `vm list`, Read From Both Ends

**Status:** Locked — 2026-10-26. Measured on isengard, 15.1-RELEASE-p5, vm-bhyve 1.7.5, with two throwaway guests made and destroyed again (`capture-vm-guests-induced.sh`); every state string read in vm-bhyve's source.

The first unit of JD-019's `vms` domain, built read-only: `GET /api/vms` lists every guest vm-bhyve knows with its state, and `GET /api/vms/{name}` adds what `vm info` says about one. The port has **no method that starts, stops or changes a guest**. Lifecycle is the next unit, with its own methods and the detaching JD-019 requires.

### Where it comes from

**`vm list`, for the listing.** It is the command Host Setup's readiness check already runs: vm-bhyve checks `vm_enable`, `vm_dir` and the datastore before listing anything, and names what is wrong. So the listing has three answers and **none of them is an error** — the firewall's position on PF not loaded (JD-034):

| `vm list` | `vm_bhyve` | |
| --- | --- | --- |
| `vm` not found | `not_installed` | `200`, an empty list |
| exit 1 with vm-bhyve's `ERROR:` line | `not_configured` | `200`, an empty list, and vm-bhyve's words in `problem` |
| the table | `ready` | `200`, the guests |

**`vm info <name>`, for one guest**: the UUID, resident memory, consoles, network interfaces and disks. It is not used for the listing. It runs `zfs`, `netstat` and `bhyvectl` per guest, it **does not say whether a guest starts at boot**, and with no guests it exits 1 with no output at all — measured.

The detail is the listing's row joined with `vm info`'s additions. The name must be one the listing has, which makes a 404 Jail Deck's decision rather than a parse of vm-bhyve's `unable to locate virtual machine` (still recognised, for a guest destroyed between the two reads). A name vm-bhyve could never have created — its own `util::check_name` rule — is a `400` before anything runs.

### The table is read from both ends

`vm list` pipes its rows through `column -t`, which pads to the widest value. Two of its columns hold spaces — `AUTO` (`Yes [1]`) and `STATE` (`Running (16783)`) — so splitting on whitespace is wrong, and measured column offsets move: marking one guest to start at boot widened `AUTO` and moved `STATE` three characters right.

Both of those are the **last two** columns, and the name, first, never holds a space. So a row is matched from both ends: the name, then `AUTO` and `STATE` in every form vm-bhyve can print, and the five columns between, none of which holds a space.

**FreeBSD's `column -t` merges an empty field into the next.** Measured: an empty `MEMORY` puts `AUTO`'s value under the `MEMORY` heading. Of the five middle columns only `CPU` and `MEMORY` can be empty — `LOADER` defaults to `none`, `VNC` to `-` — so a row with four or three of them has its datastore, loader and VNC read and **`cpu` and `memory` left unknown** rather than guessed between. A heading other than the eight measured (`-v` adds three columns) is refused, not read by position.

### Every state, from the source

vm-bhyve's states were read in `lib/vm-core` and `lib/vm-run`, not inferred from two captures:

| `vm list` | `state` | |
| --- | --- | --- |
| `Running (<pid>)` | `running` | a bhyve process for the guest; `pid` is bhyve's — measured: not `vm-run`'s, its parent |
| `Bootloader (<pid>)` | `bootloader` | `bhyveload` or `grub-bhyve` loading a kernel, before bhyve runs |
| `Stopped` | `stopped` | |
| `Suspended` | `suspended` | stopped with its state saved to disk |
| `Locked (<host>)` | `locked` | marked running by another host, in a datastore shared between hosts; `locked_by` names it |

Anything else is refused as an unrecognised row. vm-bhyve decides "running" by **`pgrep` for a `bhyve: <name>` process**, so `/dev/vmm` is not read separately here: a bhyve instance vm-bhyve does not know about is not a guest this listing can name, and JD-019 already settled that vm-bhyve owns every bhyve on a host that uses it.

### What is not re-parsed

`cpu` and `memory` are the guest configuration's own values as vm-bhyve prints them (`"2"`, `"512M"`). They are what the operator wrote, and a unit Jail Deck derived could disagree with it — JD-034's position on PF's rule text. Where `vm info` gives bytes it gives them twice, `41967616 (40.023M)`: the integer is kept and the rounding is not.

`autostart` is whether the guest is in `rc.conf`'s `vm_list`, from the listing's `AUTO`, and `autostart_order` its place there. Sections of `vm info` not read — snapshots, clone origin — and any key vm-bhyve adds are passed over.

### Read on every request

Nothing is stored (JD-011). Each `GET` runs `vm list`, and the detail runs `vm info` once more. `vm list` took 0.06 s on isengard with no guests.

### Read-only, by construction

The port has two methods, both reads, and the adapter is tested for it: every command the listing and the detail cause it to run is checked to be `vm list` or `vm info`. Starting a guest needs a new method, and JD-019's constraint with it: `vm start` does not detach.

---

## JD-036 — Starting and Stopping a Guest: Detached, Confirmed, and a Stop With a Deadline

**Status:** Locked — 2026-10-26. Measured on isengard, 15.1-RELEASE-p5, vm-bhyve 1.7.5, with a throwaway guest started, stopped and powered off (`capture-vm-lifecycle-induced.sh`), then through the API with the branch binary; vm-bhyve's `start`, `stop` and `poweroff` read in its source.

`POST /api/vms/{name}/start`, `/stop` and `/restart`, audited as `vm-start`, `vm-stop` and `vm-poweroff`. They are the first VM endpoints that change the host. Creating, changing and destroying a guest are still to come.

### `vm start` runs in a session of its own

JD-019 required `vm start` to be detached from Jail Deck. The source says why, and the capture confirms it. `vm start` launches vm-run, the supervisor that keeps bhyve running, as `$0 _run <name> >/dev/null 2>&1 &`, without job control. So vm-run and bhyve stay in **the caller's process group and session**: measured, the capture script's group was theirs. Jail Deck's runner kills a command's whole process group on a timeout (that's how a hung `service` script and its children are cleaned up), so a slow `vm start` started the usual way would power its own guest off.

The runner gained `Detach`. The command gets a new session (`setsid`), and a timeout signals that command only, never its group. That is JD-019's "or `setsid`". It was chosen over `daemon -f vm start` because `daemon` would throw away `vm start`'s output and exit status, and those are where its refusals are ("guest appears to be running already", "incomplete virtual machine configuration"). vm-run's output goes to `/dev/null`, so it never holds the runner's pipes open: measured, the pipe closed **1 second** after `vm start` began.

Measured through the API: vm-run and bhyve were in a session other than Jail Deck's, and **stopping Jail Deck left the guest running**, with the same bhyve pid.

### Nothing is believed from an exit status

`vm start` returns once vm-run is in the background, before bhyve is up. Measured: `Stopped` on the first look, then `Running (pid)` a second later. `vm stop` returns once it has sent its signals, and **exits 0 even for a guest that isn't running** (with a WARNING). So every step is confirmed in `vm list`, once a second, the way a jail's start is confirmed in `jls` (JD-030):

| step | waits for | up to |
| --- | --- | --- |
| start | `running` or `bootloader` | 15 s — measured: 1 s |
| stop | `stopped` or `suspended` | **60 s** — the guest OS's shutdown, not vm-bhyve's |
| poweroff | `stopped` or `suspended` | 15 s — measured: under 1 s |

A start that `vm start` accepted but that never shows as running is a failure. The response points at `vm-bhyve.log` in the guest's directory, where vm-run writes what bhyve said.

### A stop has a deadline, and says when it was used

`vm stop` is the ACPI power button: SIGTERM to bhyve, then again a second later. A guest that doesn't answer within 60 seconds gets **`vm poweroff -f`**, the equivalent of pulling the plug, and the answer says **`forced: true`**. The audit log keeps both steps: the `vm-stop` entry is recorded as failed ("did not answer the ACPI shutdown within 1m0s"), followed by the `vm-poweroff` entry. A guest that stops between the deadline and the poweroff is still a stop: vm-bhyve then refuses the poweroff ("doesn't appear to be a running virtual machine"), and that refusal is logged too.

**Forced poweroff is automatic**, not something the caller has to ask for. JD-019 decided a stop has a deadline. Without one, `POST /stop` on a guest that ignores the button would answer "stopped" about a guest that isn't, or hang. Reporting `forced` is what keeps the shortcut honest.

**The power button was not ignored here.** JD-019 measured a Debian guest ignoring it before its OS was up. A guest with no OS at all, sitting in UEFI, powered off within the second `vm stop` itself spends, every time it was asked: three stops, one of them in the guest's first second. So the poweroff fallback hasn't happened on a real guest yet. It is tested against a scripted vm-bhyve, including the second either side of the deadline. Seeing it for real needs a guest with an OS, which arrives with image templates.

*Measured 2026-10-26 with one (JD-037's capture): a Debian 13 guest stopped 3 seconds into its boot, still in the firmware or GRUB, went off at once. Stopped at 10 seconds, and again at 60, it **ignored the button for the whole 70 seconds** that were watched, and `vm poweroff -f` then stopped it. That guest had no network interface, so systemd waited for one and the boot took 141 seconds; a guest whose boot is that slow is the one the deadline exists for. One more state turned up: for about a second while the guest powered itself off, `vm list` showed **`Locked (isengard)`**, the host's own name, with bhyve gone and vm-run still exiting. A start in that second was refused as `locked`. Since 2026-10-28, a lock naming **this host** is waited out, looking once a second for up to 10 seconds (`OwnLockWait`), before start, stop, restart or destroy decides anything; one that outlasts that is refused in its own words. A lock naming another host is still refused at once.*

### Idempotent, and refused only where vm-bhyve can't be trusted

- **Start** of a `running` or `bootloader` guest, and **stop** of a `stopped` or `suspended` one, run nothing and answer the guest as it is, as a jail's start does. Nothing ran, so nothing is audited. **Starting a `suspended` guest resumes it**: vm start finds the saved state.
- **`locked`** is refused (`409`) for every operation: another host holds the guest in a shared datastore.
- **`bootloader`** is refused for stop and restart. vm-bhyve's stop asks on its terminal before killing a boot loader (`util::confirm`), and with Jail Deck's `/dev/null` for a terminal it declines and exits 0 **without saying so**, read in its source. Reporting that as a stop would be false.
- **Restart** is Jail Deck's stop (deadline and fallback included) followed by start, not vm-bhyve's `restart`, which asks the guest to reboot through the power button and has no deadline. A forced stop shows as `forced: true` even though the guest is running again by the time the answer comes.

Like a jail's, these are detached from the request: a client that disconnects does not stop a lifecycle step halfway. Each step is bounded by its own timeout, and the HTTP server has no write timeout for that reason.

---

## JD-037 — Image Templates for VMs: a Verified Archive, a zvol, and a Clone the Host Never Tastes

**Status:** Locked — 2026-10-26. Measured on isengard, 15.1-RELEASE-p5, vm-bhyve 1.7.5, by fetching Debian 13's genericcloud image, writing it into a zvol and booting a guest from a clone of it (`capture-vm-images-induced.sh`, run twice); vm-bhyve's `create` and `destroy` read in its source.

An **image template** is to a VM what a release template is to a jail (JD-027): something prepared once and cloned for every guest. `PUT /api/vm-images/{name}` prepares one, `GET` lists and shows them, `DELETE` removes one that no guest uses. Creating a guest from one is the next step, and the part of it this measured is recorded here so that step starts from facts.

### Where an image comes from: a source the adapter knows

The request names a **source**, not a URL: `{"source": "debian-13"}`. The adapter knows where that source lives, which file is the disk, and which checksum file vouches for it, the way the release adapter knows the FreeBSD mirror (JD-010). One source to start with:

| source | archive | checksum | disk in the archive |
| --- | --- | --- | --- |
| `debian-13` | `cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.tar.xz`, 217 MiB | `SHA512SUMS` beside it | `disk.raw`, 3 GiB |

**Why the `.tar.xz` and not the `.qcow2`** (342 MB) or the `.raw` (3 GiB): it is the smallest, and `tar` in base reads it. A qcow2 needs `qemu-img`, which JD-019 already declined to depend on.

**Why a catalog and not any URL with a checksum:** cloud images do not share a format. Debian ships a raw disk in a tar, Ubuntu a qcow2, others an `.xz` of a raw disk. A URL field would promise all of them and deliver one. A named source is one format the adapter actually handles, and another source is an entry plus, at most, a new way to unpack. An operator-supplied URL can come later as a source of its own, with the format stated.

**Verification is the publisher's checksum, over HTTPS.** Debian publishes `SHA512SUMS` for these images, and no signature beside it, so a checksum fetched from the same place guards against corruption, not against the server. That is the same strength as the release template's MANIFEST (JD-008's stage 1). The archive is downloaded to `<file>.part` and **renamed only once its SHA-512 matches**, so an archive under its own name is always a verified one, and "fetched" can be read off the disk. `fetch -a` resumes a `.part`.

Measured: SHA512SUMS 2 s, the archive **69–79 s**, the checksum 1 s.

**"latest" moved during the measuring.** Debian published a new build on 2026-10-26: the archive is dated 19:10 UTC and `SHA512SUMS` **19:24 UTC**, so for fourteen minutes the directory held a new archive beside the old checksums. A fetch in that window fails verification and its `.part` is removed, and asking again later succeeds — the failure is the honest outcome, not one to retry around. The two captures fetched different builds (`2a813040…` and `893deb85…`), which is what recording the checksum on the image is for.

### The image is a zvol, written straight from the archive

```
zfs create -s -V <size of disk.raw> -o volmode=dev <datastore>/.images/<name>
tar -xOf <archive> disk.raw  >  /dev/zvol/<datastore>/.images/<name>
zfs snapshot <datastore>/.images/<name>@base
```

- **Under vm-bhyve's own datastore**, `tank/vm/.images` on isengard, so images and guests share a pool and a guest's disk can be a clone. A dot-name is not a guest: `vm list` was unchanged with it there. The archives live in the same directory, `/vm/.images`, and are kept, as `base.txz` is, so an image can be rewritten without downloading again.
- **Its size is `disk.raw`'s**, read from `tar -tvf` (3 GiB, 13 s, since xz has to be read through to list it). Sparse: measured, the written image used **541 MiB** of the pool for 923 MiB of data, with compression on.
- **No `dd`, no shell, no temporary file.** tar writes the disk to its standard output, and the runner gained `StdoutFile` to point that at the zvol. Measured with a synthetic archive: tar's writes are 16 KiB and 64 KiB, the result is byte-identical, and a dev-mode zvol accepts even an unaligned write. Writing the real image took **18 s**.
- **Provenance is on the zvol**, as user properties set when it is created: `jaildeck:source` and `jaildeck:sha512`, the checksum of the archive it was written from. Debian's "latest" moves, and the checksum names the exact build. Recorded on the dataset, not in Jail Deck (JD-011).
- **`@base` makes it ready**, as for a release template (JD-007), and the states are read the same way (JD-008): `ready`, and `written` for a zvol with no `@base` (a stage that stopped). `fetching` and `writing` come from what this process is doing; an image being fetched has no zvol yet and is listed all the same, because the resource a client watches has to exist from the start. **"Fetched" belongs to the source, not the image**: one archive can be written into any number of images, so the listing's `sources` say whether each one's verified archive is on the host, and a prepare from a fetched source starts at the write. Preparing an image that is `written` is refused, as an extracted template is: a half-written disk looks like a whole one.

### `volmode=dev`, on the image and on every clone

A guest's disk is a clone of `@base`, grown to the size the guest asks for. **With GEOM's default `volmode`, growing it breaks the guest.** FreeBSD tastes the zvol, finds the image's GPT, and with `kern.geom.part.auto_resize=1` (the default) moves the backup header to the new end by itself, then holds the disk **open for exclusive write** until someone runs `gpart commit` or `gpart undo`. Measured, both runs: the kernel says so (`GEOM_PART: … was automatically resized`), the consumer is `r1w1e1`, `zfs destroy` answers "dataset is busy", and a guest started on it found **nothing bootable** on its disk and sat in the firmware's menu. `vm destroy` then failed too, and only said "failed to destroy ZFS dataset", because it sends `zfs destroy`'s own message to `/dev/null`.

`volmode=dev` exposes a zvol as a plain device and keeps GEOM out of it entirely. It goes on `.images`, so every image inherits it, and **explicitly on each clone**, which inherits from the guest's dataset rather than the image. Measured with it: no partition devices on the host, the guest booted Debian, **cloud-init grew the root filesystem to the new size by itself** (`EXT4-fs (vda1): resized filesystem` 8 s into the boot; the GPT's backup header moved from sector 6291455 to 16777215), and `vm destroy` exited 0. It is also the right default regardless: the host has no business parsing a guest's partition table.

### A guest's disk, measured for the next step

`vm create` makes `disk0` itself and has no way to be handed one. vm-bhyve can import an image (`-i`), but only through `qemu-img`. So a guest is created as usual, with its cloud-init seed (`-C`), and its `disk0` is replaced:

```
zfs destroy <datastore>/<guest>/disk0
zfs clone -o volmode=dev -o volsize=<size> <image>@base <datastore>/<guest>/disk0
```

- The size can be given in the clone itself; measured, `-o volsize=8G` was accepted. A clone costs **56 KiB** when made, and 5.6 MiB after its first boot.
- vm-bhyve finds the clone where it expects `disk0`, and **`vm destroy` takes it away** with the guest, because it destroys the guest's dataset recursively. The image's `@base` is then free again.
- `vm create -C` writes the seed ISO at the guest's **first start**, not when it is created (`vm info` showed it missing until then). Its user-data is read: a `power_state` in it powered the guest off after its first boot, 141 s in, with no network to wait for.

### Removing an image

`DELETE /api/vm-images/{name}?confirm=<name>` destroys the zvol and its snapshot, with the same `confirm` a template's removal asks for: an image is a download and a write to make again. **It is refused while any clone of `@base` exists**, naming the guests (`zfs get clones`): ZFS refuses anyway ("snapshot has dependent clones"), and the refusal is better said in terms of guests than of datasets. The archive is kept; it belongs to the source, and another image may be written from it.

### Operations

Each stage writes its own audit entry: `fetch-image`, `write-image`, `seal-image`, and `destroy-image` for a removal. Like the template's, preparing is detached from the request and answers `202` (JD-008, which already listed "importing a VM image" among them).


---

## JD-038 — Creating a Guest From an Image: vm create, a NIC on the Operator's Switch, and a Cloned Disk

**Status:** Locked — 2026-10-26. Measured on isengard, 15.1-RELEASE-p5, vm-bhyve 1.7.5, by making a guest from the kept `debian-13` image on a throwaway switch, reaching it over SSH, and destroying it (`capture-vm-create-induced.sh`); then through the API with the branch binary. vm-bhyve's `create`, `add` and cloud-init seed read in its source.

`POST /api/vms` creates a guest from a VM image template (JD-037). `DELETE /api/vms/{name}?confirm=<name>` destroys a stopped one. Together with JD-036's lifecycle they are the milestone's completion criterion: a Linux VM created from an image with cloud-init, reached over the bridge, stopped and destroyed from the API.

### Four steps, three of them vm-bhyve's

```
vm create -t jaildeck -c <cpu> -m <memory> -s <disk> -C [-k <keys>] [-n <netconfig>] <name>
vm add -d network -s <switch> <name>
zfs destroy <datastore>/<name>/disk0
zfs clone -o volmode=dev -o volsize=<disk> <image>@base <datastore>/<name>/disk0
```

- **A template of Jail Deck's own**, `jaildeck.conf` in the datastore's `.templates`, because `vm create` needs one and vm-bhyve's `default.conf` boots with bhyveload from a file disk. UEFI, one virtio disk, **no NIC**. It is written when absent or different and is otherwise left alone; edits to it do not last.
- **The NIC is added on the switch the request names**, with `vm add`. `vm create` has no switch option, but it does generate `network0_mac`, and the seed's `network-config` matches the NIC by that MAC (read in its source). Adding the NIC afterwards makes it `network0`, with that MAC: measured, `eth0` came up with the seed's address and default route.
- **The disk is a clone of the image**, replacing the one `vm create` made, at the requested size and `volmode=dev` (JD-037). On first boot the guest grew its root filesystem into it: 7.8 GiB of the 8G clone in the capture, 9.7 GiB of 10G live.
- **cloud-init carries only what vm-bhyve's own seed carries**: the image's default user with `ssh_keys`, the guest's name as its hostname, and `network` as a static address, gateway and nameservers (`-n`). Without `network` it is DHCP. A cloud image has no password, so a guest with no key is reachable only on its console.
- **Measured:** `vm create` 2 s, the clone 1 s, **reachable over SSH 18 s after `vm start`** (16 s after the API answered, live), 13 s on a second boot. A booted guest on a network obeyed the power button in about 2 seconds.

### Switches are the operator's, and checked

A switch is a bridge and an entry in vm-bhyve's `system.conf`. Like the bridge VNET jails use (JD-017), it is the operator's: Jail Deck never creates one. **It does check that the named one exists**, because vm-bhyve does not: measured, `vm add -d network -s jd-nosuchsw` exited 0, and the guest started with a tap attached to no bridge and a dead NIC inside. The refusal lists the switches there are.

### Checked before anything runs; undone when a step fails

Everything that can be refused is refused before `vm create`: the name (vm-bhyve's own rule), CPU from 1 to 64, memory as vm-bhyve writes it (`512M`, `2G`), a disk in M, G or T **no smaller than the image**, each SSH key, each address (parsed as one, which also keeps netconfig's `;` out), that the image is ready, that the name is free and that the switch exists.

**Keys are narrower than `authorized_keys` allows.** vm-bhyve writes each one into user-data as an unquoted YAML list item, `  - <key>`, so a comment holding `: ` would turn the item into a mapping and cloud-init would install no key at all. The comment is limited to letters, digits and `@._+-`.

**A step that fails after `vm create` destroys the guest again**, audited as `vm-destroy`, and the error names the step. A guest without its NIC, or with the 8G empty disk `vm create` made instead of the image, is one vm-bhyve would start and that boots nothing, which is worse than no guest. If that destroy fails too, the error says the guest is still there, half made. **A start that fails leaves the guest**: it is whole, and starting it is a separate thing that can be tried again.

### Destroying

`vm destroy -f`, which destroys the guest's dataset recursively and its clone with it; the image's `@base` is then free (measured: `clones` back to `-`). **A running guest is refused (`409`)**, as vm-bhyve refuses it ("appears to be running on isengard (locked)", measured). Stopping is a decision with its own deadline (JD-036), and folding it into a destroy would hide the poweroff. `confirm` is the guest's name.

### Not yet

- `PUT /api/vms/{name}` as an idempotent ensure, as jails have (JD-016). Comparing a guest to a spec needs the seed read back, and nothing needs it yet.
- `cpuset`, more than one NIC, a second disk, user-data beyond keys. vm-bhyve can do each; none has a consumer.
- A DHCP guest is not measured: every measurement here gave an address.

**Amended 2026-10-29 — a console password (#152).** "A guest with no key is reachable only on its console" above was wrong: a cloud image's default user is locked, so its console stops at the login prompt and nobody gets past it. A guest can now be given **`console_password`**, on `POST` and `PUT /api/vms` and in the form:

- **It is hashed before it leaves Jail Deck**, with bcrypt from `golang.org/x/crypto`, already a dependency for argon2id (JD-003); SHA-512 crypt, which the issue proposed, would have meant writing or adding one. Debian 13's libxcrypt takes bcrypt's `$2a$` form: measured, the shadow entry was `$2a$10$...` and the console logged in. The password is never stored, logged or answered; the audit records `vm create ... -u <file>`, and the file lives only for the command.
- **It needs user-data of Jail Deck's own.** `vm create` takes `-u <file>` or `-k <keys>`, never both ("-u and -k are mutually exclusive", read in `vm-core`), and copies `-u`'s file as it is. Jail Deck writes what vm-bhyve would have — `resize_rootfs`, `manage_etc_hosts`, the keys — and adds `password` (the default user's, whatever the image names it), `chpasswd: { expire: false }`, and **`ssh_pwauth: false`, so the password opens the console and not SSH**. Without a password nothing changes: `-k`, and vm-bhyve's own user-data.
- **Measured live** on isengard with the branch binary, a throwaway guest from `debian-13`: the console logged in as `debian` with the password; SSH with a key worked; SSH offering only a password was refused (`Permission denied (publickey)`); `sshd -T` showed password and keyboard-interactive authentication off; the password was in neither the seed, the audit log nor the service log. The seed is kept as `vm_pw_user_data`, its key and hash replaced.
- **`PUT` compares it without saying it.** The hash is read back from the seed and the request's password checked against it. A difference is `set`, `none` or `another`, never a value.
- **From 8 to 72 bytes, no control characters:** bcrypt reads no more than 72, and a console can't type a control character.

This is a break-glass login, not a way in for everyday use: on a platform with tenants, whoever creates the guest sets it, and an operator opening the console reaches a login prompt (jaildeck#155, otter_cloud#142).

**Amended 2026-10-30 — the guest's directory is made private.** The seed's `user-data` is 0600, but the directory around it was not: `vm create` leaves it 0755, and the first start writes `seed.iso` into it 0644, with `user-data` inside. Measured as a plain account (`capture-vm-private-dir-induced.sh`, `vpd_*`): the configuration and the ISO could be read, and the hash with it. **A create now makes the directory 0700 right after `vm create`** (`vm-make-private`, audited), before anything can start the guest, and a failure there destroys the guest again, as any later step's does. vm-bhyve keeps the mode across starts and stops, and `vm start`, `vm list` and `vm destroy` work as before, measured. Every guest gets it, password or not: the configuration and seed are root's business. **A guest made before this keeps its directory as it was**; `chmod 0700 <datastore>/<guest>` does the same by hand.

---

## JD-039 — A Signed Package Repository: CI Builds and Attests, a Host Pulls, Verifies and Signs

**Status:** Locked — 2026-10-26. Measured with a trial repository: a package built in CI from `v0.16.0`, verified, signed and served, then installed, upgraded, rolled back and attacked from isengard (#113).

Hosts install and upgrade Jail Deck with `pkg` alone, from a signed repository. That replaces building each release from its tag on the host itself, as every release since v0.11.0 was, and is the second half of the Packaging and Distribution milestone.

### Two halves, and the key only in the second

- **CI builds and attests.** `.github/workflows/package.yml` runs on a published release: `make package` from the release's tag in a FreeBSD 15.1 VM on GitHub's Linux runners, still a native build, as `package.sh` requires. The `.pkg`, its `.sha256` and a build provenance attestation are attached to the release. Measured: under two minutes, and the same name, version, ABI and three files as the package built on isengard from the same tag.
- **A host of the owner's pulls, verifies and signs.** `packaging/freebsd/publish-repo.sh`, run periodically by an unprivileged user that owns the repository directory and the signing key. It accepts a package only if its checksum matches and its attestation says: built in `ottermq/jaildeck`, by `package.yml`, from **that release's tag**. It then rebuilds the repository from every accepted package, signs it with `pkg repo`, and swaps it in as one symlink.

**Why pull, not push.** Nothing on the repository host is reachable from the internet, and no deploy key or signing key sits in CI. A compromised workflow can attach a package, and the host refuses it, because no attestation for a tampered file verifies. The concrete host, and how it serves the repository, are deliberately not described in this public repository.

**Rejected:**
- **A bare repository with a post-receive hook:** it reacts to pushes rather than releases, and needs a build toolchain on the repository host.
- **A self-hosted Actions runner:** GitHub's runner does not support FreeBSD, and a runner would execute repository code on the host that holds the key.
- **Signing in CI:** that puts the key where the code that could misuse it runs.

### What was measured

| | result |
| --- | --- |
| attestation fetched with no token | the public attestations API answers anonymously; `gh attestation verify --bundle` then checks it against Sigstore with no login (plain `gh attestation verify` insists on one) |
| a tampered package | refused by the attestation check |
| built from a branch | refused once `--source-ref refs/tags/<tag>` is required |
| built by another workflow | refused once `--signer-workflow …/package.yml` is required |
| **a `workflow_dispatch` rerun** | **records the branch it was dispatched from, not the tag, so it never qualifies**: only the run the published release triggers does |
| a catalogue signed with another key | "Invalid signature, removing repository"; `pkg` keeps the last good catalogue |
| …and a swapped package with it | refused against that catalogue: "fetch exceeds expected package size" |
| …on a fresh client | nothing installable |
| `pkg update`'s exit status in all three | **0**: it proves nothing, and nothing relies on it |
| fresh install, upgrade, rollback | all from the repository; rollback is `pkg install -f jaildeck-<older>`, because the catalogue lists every version kept, so every accepted package is kept |
| `pkg repo` over an empty directory | refused ("No package files have been found"); an empty pool publishes nothing |

### Kept simple on purpose

- The pool is the record of what is published: a package is accepted once and kept. A rejected one is kept under `rejected/` as evidence and never retried. A failure to reach GitHub is not a verdict, and is retried next run.
- Releases before the workflow existed have nothing attached. `SINCE` keeps the job from looking for them every run.
- No push notification: the job polls every 15 minutes, which is soon enough for a release, and costs one anonymous API call when nothing is new.

---

## JD-040 — The Default VM Network: a Switch Jail Deck Owns, NAT Through an Anchor File

**Status:** Locked — 2026-10-28. Measured on isengard with a throwaway private switch, two guests and PF loaded only for the measurement (`capture-vm-network-induced.sh`), and a second measurement of PF's `load anchor` and anchor reloads. The three ownership lines below were approved by the owner. First step of #118.

A guest can't be reached unless it's on a network, and until now that meant someone at a root shell running `vm switch create`, `vm switch address`, and whatever NAT their host needed. This record gives every node **one default network**, put in place by one explicit, idempotent step: `jaildeck init vm-network` or `PUT /api/networks/default`. `GET /api/networks/default` reports it part by part.

### What it is

- **A standard vm-bhyve switch**, `jaildeck` by default (`JAILDECK_VM_SWITCH`), with **private ports** and **the host's address on it** (`JAILDECK_VM_ADDRESS`, default `10.88.0.1/24`). That address is the guests' gateway.
- **IP forwarding**, now (`sysctl net.inet.ip.forwarding=1`) and at boot (`sysrc gateway_enable=YES`).
- **Outbound NAT**, in the PF anchor `jaildeck/vmnet`, whose rules Jail Deck writes to `<JAILDECK_PF_ANCHOR_DIR>/vmnet.conf` (default `/usr/local/etc/jaildeck/pf`). It goes out through the interface of the default route, or `JAILDECK_VM_EGRESS`.

### What was measured

| | guest to guest | guest to host | guest to the internet, DNS |
| --- | --- | --- | --- |
| shared switch | reaches (ICMP and TCP) | reaches | no |
| **private** switch | **blocked**, both | reaches | no |
| private, with one NAT rule in `jaildeck/vmnet` and forwarding on | still blocked | reaches | **reaches** |

- **`vm switch private <name> on` is the same mechanism JD-017 measured for jails.** vm-bhyve marks each guest's tap `PRIVATE` on the bridge **as the guest starts** (read in its source, and seen in `ifconfig`). A guest already running keeps its shared port until it restarts, and the answer says so.
- **`load anchor "jaildeck/vmnet" from "<file>"` in `pf.conf` loads the anchor's rules from Jail Deck's file** whenever PF loads `pf.conf`, so they survive a reboot or a `service pf reload`. Reloading only the anchor (`pfctl -a jaildeck/vmnet -f <file>`) replaces its rules and nothing else. `pfctl -n` refuses a bad file with its line and reason (a `/33` netmask, measured), and the loaded rules stay as they were.
- **Whether the operator's lines are in place can be read from PF itself:** with them, `pfctl -s nat` prints `nat-anchor "jaildeck/*" all`; without them, nothing. An anchor whose `nat-anchor` is gone **keeps its rules but isn't evaluated**.
- **Enabling PF over SSH can drop that SSH session.** It happened during the measurement: a ruleset that keeps state (most do) starts tracking the already-open connection without its window scaling, and later drops its packets. A new connection works at once. The remedy text says so, because enabling PF is the operator's step.

### Who owns what

The three lines the earlier records drew, moved where the owner approved:

1. **The switch** (JD-038 said switches are the operator's): **Jail Deck creates and owns one, the default network's.** It does so only on the explicit setup step, never at install. It adopts a switch of that name that's half made (no address, not private), and **refuses rather than clobbers** one that isn't a standard switch or whose address isn't the configured one: `409`, before anything runs. Every other switch stays the operator's.
2. **IP forwarding:** **Jail Deck sets it**, now and in `rc.conf`, on the same explicit step, the way it already maintains `jail_list`. Both are audited.
3. **PF** (JD-020: never write `pf.conf`, never enable PF): **unchanged.** The operator adds three lines to `pf.conf` once:
   ```
   nat-anchor "jaildeck/*"
   anchor "jaildeck/*"
   load anchor "jaildeck/vmnet" from "/usr/local/etc/jaildeck/pf/vmnet.conf"
   ```
   **Jail Deck owns only the file**, and loads it into the anchor after validating it. This is JD-020's phase 3, "owned anchors". The `anchor` line is unused by the default network. It's there so the rules between tenant networks (#118 step 2) need no second edit.

Every part is reported with its **owner**. Jail Deck's are put in place by the setup step, audited as `create-vm-switch`, `set-vm-switch-address`, `set-vm-switch-private`, `enable-ip-forwarding`, `enable-ip-forwarding-at-boot`, `write-pf-anchor` and `load-pf-anchor`. The operator's carry a remedy: PF, `pf.conf`, and the uplink when there's no default route. A failing operator part is never worked around. With no default route, no NAT rule is written at all rather than one with no interface in it, which is a bug the tests caught.

`usable` means a guest on the network reaches the host, and no other guest. `ready` means every part passes, NAT included.

### Not yet

- **Addresses are typed in.** The default network has no DHCP server, so the create form gives a guest on it a static address, with the gateway filled in. Jail Deck allocating them is #118's next step, and it also answers "which address do I connect to".
- **Networks per tenant**, the rest of #118, and the read-only view of every network, #128.

---

## JD-041 — A Guest's CPU Pin, and the Idempotent PUT for VMs

**Status:** Locked — 2026-10-28. Pinning measured on isengard with a throwaway guest (`capture-vm-pin-induced.sh`). The `PUT` follows JD-016 as the jails' does. These are the two of the three "left for later" in the Virtual Machines milestone. The third, a serial console, is #123's and needs its own design note.

### The pin

**vm-bhyve has no setting for pinning.** It hands `bhyve_options` to bhyve as they are, and bhyve's `-p <vcpu>:<hostcpu>` pins one vCPU. vm-bhyve's own sample configuration uses exactly that. So a pin is a `cpuset` in the request, `[2, 3]`, meaning vCPU 0 on host CPU 2 and vCPU 1 on host CPU 3. Jail Deck writes it into the guest's configuration the way vm-bhyve's `config::set` writes any setting:

```
sysrc -f <datastore>/<name>/<name>.conf bhyve_options="-p 0:2 -p 1:3"
```

It's a step of its own in the create, audited as `vm-pin-cpus`, and a guest whose pin fails is destroyed again, as with every other step (JD-038).

**What was measured**, reading each vCPU thread's cpuset with `cpuset -g -t`:

| `bhyve_options` | vCPU 0 | vCPU 1 | guest |
| --- | --- | --- | --- |
| none | 0–15 | 0–15 | runs |
| `-p 0:2 -p 1:3` | **2** | **3** | runs |
| `-p 0:2` | 2 | 0–15 | runs |
| `-p 0:2 -p 1:999` | — | — | **bhyve exits 134; `vm start` exits 0** |

**What the API takes:**
- **One host CPU for every vCPU, each a different one.** bhyve accepts a partial pin, but a guest half pinned isn't what anyone asking for a cpuset meant, and two vCPUs on one host CPU make the guest compete with itself.
- **Every CPU the host has, checked before anything runs** (`hw.ncpu`). A CPU the host lacks is found by bhyve only at start, by aborting, while `vm start` reports success. JD-036's start would notice the guest never came up, but only after its wait, and with no reason to give.
- **Read back from the file, never kept** (JD-011). `GET /api/vms/{name}` carries `cpuset` when `bhyve_options` is exactly a pin as Jail Deck writes it. Options anyone else wrote aren't mistaken for one.

**Not taken:** `cpuset(1)` on the bhyve process after it starts. That would need Jail Deck to act at every start, including vm-bhyve's own restart of a guest that rebooted, and at boot through `rc.d/vm`, where Jail Deck isn't involved at all. The configuration file is read at every one of those.

### The PUT

`PUT /api/vms/{name}` takes `POST /api/vms`'s body and does what `PUT /api/jails/{name}` does (JD-016):
- **absent:** create it, `201`;
- **there and matching:** `200`, nothing run;
- **there and different:** `409` with `differences`, each as `{field, want, have}` in the request's own field names, and the guest left exactly as it is.

What the guest was made with is read off the host. Each piece was measured with JD-038's guest:

| field | read from |
| --- | --- |
| `image` | disk0's clone origin, compared against the image's `@base` |
| `disk` | disk0's `volsize` |
| `cpu`, `memory`, `cpuset`, `switch` | the guest's configuration file |
| `network.*` | the seed's `network-config`, which vm-bhyve writes only for a static address. A DHCP guest has none, read in vm-bhyve's `core::create_cloud_init` |
| `ssh_keys` | the seed's `user-data`, which vm-bhyve always writes |

- **Defaults resolve the same way on both sides.** A request that leaves `cpu`, `memory` or `disk` out matches the guest those defaults made.
- **`start` isn't compared**, for the jails' reason: a guest stopped for maintenance would refuse every `PUT`.
- **A request a create would refuse is refused, not compared.** For example, a cpuset of the wrong length is a `400`, not a difference.
- **A guest Jail Deck can't compare is a `409` that says why:** it's outside the default datastore, or it has no cloud-init seed, so it wasn't made from an image by Jail Deck.

**Not yet:** changing a guest. A `PUT` that differs says how, and the client decides. Resizing CPUs or memory, or re-pinning a stopped guest, would be a `PATCH` with its own record, as #119 is for jails' limits.

---

## JD-042 — The Browser Console: a WebSocket, a PTY for Jails, the Raw nmdm Device for VMs

**Status:** Locked — 2026-10-28. The design follows the owner's research note and its review. The VM half was measured on isengard (`capture-vm-console-induced.sh`, using `conprobe` from the same directory). The jail half is measured in the PR that builds it. This is #123's design note. It also records a change of rule: **Jail Deck takes small, focused dependencies where a solved problem has a mature library.** It still takes no frameworks.

### Shape

```
xterm.js  ⇄  WebSocket  ⇄  console service (auth, one session registry, audit)
                                ├── jail: jexec -l <jail> /bin/sh -l on a PTY
                                └── VM:   /dev/nmdm-<name>.1B, raw
```

- **Endpoints:** `GET /api/jails/{name}/console` and `GET /api/vms/{name}/console`, upgraded to a WebSocket behind the existing `RequireAuth`.
- **Transport:** `github.com/coder/websocket`. It's context-aware, safe for concurrent writes, checks the `Origin` by default, has no dependencies of its own, and passes Autobahn.
- **Messages:** binary frames carry the terminal's bytes. Text frames carry control messages as JSON: `{"type":"resize","cols":120,"rows":40}` from the page, and `{"type":"closed","reason":"..."}` from the server before it closes.
- **Jail shells:** `github.com/creack/pty` puts the shell on a PTY. That's what `vi`, `top` and line editing need, and what lets a resize reach the shell.
- **Front end:** `@xterm/xterm` and `@xterm/addon-fit`, bundled into the binary as everything else is (JD-009).

### The VM's console device, measured

Measured on a Debian guest made as Jail Deck makes one, with a getty on its serial console:

| what | result |
| --- | --- |
| the host's end, `/dev/nmdm-<name>.1B`, as first opened | `echo icanon isig icrnl ixon opost`: a terminal's normal processing |
| opened and **made raw at once** (x/term's `MakeRaw`), three returns | `jd-cap-con login:` three times, nothing else |
| **left as opened**, three returns | **17,105 bytes of newlines in 9 s.** Everything the guest printed was echoed back to it as input, and its getty answered each line with another. |
| raw again, afterwards | the guest was still taking the echoed input: `login: Password: … Login incorrect` |
| a second open by root, while the first holds `TIOCEXCL` | **succeeds**, and `cu` connects too. FreeBSD lets root past the exclusive flag, and Jail Deck and `vm console` both run as root. |
| the guest reset (a reboot) while open | the descriptor keeps working, and the new boot's output arrives on it. In an earlier run, against firmware with nothing to boot, a write got `EIO` and the read reached end of file. That run wasn't kept. |
| the guest powered off while a reader waits | **nothing for 60 s: no end of file, no error.** A write still succeeds. The device disappears only once Jail Deck closes it. |
| opening the device of a guest that isn't running | **succeeds:** nmdm creates the pair on open. A session there would talk to nothing. |

What follows from that:

- **The device is made raw the moment it's opened, before a byte is read or written.** Left as opened, it types the guest's own output into its login prompt. This is what `vm console`'s `cu` does too.
- **The path comes from `vm info`, for a guest that `vm list` says is running.** It's never taken from the request, and it's never derived from the name alone, since nmdm would create a pair for any name. The device is opened with `O_NONBLOCK`, so that Go's poller manages it and a close interrupts a blocked read.
- **Jail Deck watches the guest, not the device.** A powered-off guest gives the reader nothing at all, so a VM session checks `vm list` every few seconds. It closes with `guest-stopped` when the guest stops. End of file or `EIO` on the device ends the session too, with `console-closed`.
- **One session per VM console, in Jail Deck.** A second request gets a `409`. An outside `vm console` or `cu` can't be kept out: `TIOCEXCL` doesn't stop root, as measured. The page says so.
- **Closing the console doesn't log anyone out of the guest.** The page says this once, beside the console.

### Sessions

- **Authentication:** the session cookie, as every page request uses it. A browser can't send `Authorization` on a WebSocket, so an API token works for non-browser clients only.
- **Expiry:** a session ends when the login that opened it expires or is revoked. It isn't tied to the moment it was opened, so the console checks the session as it runs.
- **Origin:** the library's default check stays on: the `Origin` must match the `Host`. Behind a proxy that rewrites `Host`, the allowed origins are set rather than the check turned off.
- **Idle timeout:** 30 minutes with no input from the page by default (`JAILDECK_CONSOLE_IDLE`). Output doesn't count, and neither do the WebSocket's own pings, which keep the connection itself healthy.
- **Audit:** `console-open` and `console-close`, with the target, the reason it closed (`client`, `idle`, `session-expired`, `shell-exited`, `guest-stopped`, `jail-stopped`, `console-closed`) and how long it lasted. **No keystrokes and no output are recorded, in the audit log or in any log.** The audit entry gains a duration and a reason.
- **To verify while building:** the server's 30-second `ReadTimeout` must not reach a hijacked connection, and the request-log middleware must let the upgrade through. Tests will show both.

### Order

1. The transport, the session service and xterm.js, with the **jail shell**. Measure the PTY first: a jail stopped mid-session, and a shell that exits.
2. The **VM console** on the same service, as measured above.

**Amended 2026-10-28: the jail shell, measured** (`capture-jail-console-induced.sh`, `ptyprobe`):

- **`jexec -l` passes `TERM` and nothing else** of Jail Deck's environment into the jail; the login shell sets its own `PATH`, `HOME` and `SHELL`. So the console passes `TERM=xterm-256color` and nothing else.
- **A resize reaches the shell** (`pty.Setsize`), and **a shell that exits ends the read at once**, with `jexec` exiting 0. The session closes with `shell-exited`.
- **The PTY master must be made non-blocking.** Closed while a blocking read waits on it, it neither interrupts the read nor hangs up: the shell and the command it was running stayed alive in the jail, and `cmd.Wait` never returned. On a non-blocking duplicate, `Close` ends the read at once, `jexec` gets `SIGHUP`, and nothing is left behind. Every console session ends by closing that duplicate.
- **The service stopping writes no `console-close`.** Jail Deck installs no signal handler (it never has), so `service jaildeck stop` ends the process outright. The kernel then closes the PTY masters, and the shells get the hangup and end. Nothing stays behind; only the close entry is missing.
- **An open shell makes a jail stop take 10 s instead of under one.** `jail -r` waits for it and then kills it. So stopping, restarting or destroying a jail first closes its console sessions, with `jail-stopped`, and the stop is as quick as without one.

**Amended 2026-10-28: the VM console, built and checked live** on a guest made from the Debian image:
- The device was raw while the session held it (`-icanon -echo -ixon`), and a return got `<name> login:` back.
- Another origin got a `403`, and a second session a `409`.
- **Jail Deck stopping the guest closes its console first.** A guest powered off from the host's shell was caught by the session's own look at `vm list` and closed with `guest-stopped` 2.9 s later. Either way, no nmdm device was left behind.

---

## JD-043 — Tenant Networks: a Bridge Each, Kept Apart by PF in Jail Deck's Anchor

**Status:** Locked — 2026-10-28. Measured on isengard with two throwaway tenants, each a bridge with a VNET jail and a Debian guest on it (`capture-tenant-network-induced.sh`). The three ownership lines below were approved by the owner. Second step of #118.

Otter Cloud runs several instances per tenant that must reach each other and the outside, and no other tenant's. JD-040 gave a node one default network with private ports, which keeps every guest apart, including a tenant's own. This record gives each tenant **a network of its own**, created and destroyed through the API.

### What was measured

| | inside a tenant (guest↔jail) | across tenants | the other tenant's gateway, the host's SSH there | the internet |
| --- | --- | --- | --- | --- |
| a bridge each, forwarding on, no PF | reaches | **reaches**: the host routes it | **reaches** | no |
| + one tenant's rules: pass to own gateway, then block the rest | reaches | **blocked** | **blocked** | **reaches**, through NAT |
| the same rules with the block first | reaches | blocked | blocked | — the host's own traffic to its guests was blocked too: SSH from the host stopped working |
| VLANs on one bridge (`vlanfilter`, 15.1), no PF | reaches | **reaches**: routed again | reaches | no |

- **Isolation is PF's, whichever layout is used.** With forwarding on, which a network of guests needs, the host routes one tenant into another. VLANs separate the link layer only.
- **The order of a tenant's two rules matters.** The pass to its own gateway has to come before the block of `self` and of other networks. With the block first, it also caught the replies to the host's own traffic.
- **VLAN filtering works on 15.1:**
  - per-member untagged VLANs keep the members apart;
  - the host's gateways work as `vlan(4)` interfaces on the bridge;
  - a guest's reboot keeps its tap, still in its VLAN.

  But a `vm start` makes a new tap, which vm-bhyve adds to its switch's bridge with no VLAN. Jail Deck would have to tag it at every start, and until it did, the tap would sit untagged on the shared bridge.
- **Bridges are cheap:** 256 were created in 1 s and destroyed in 3 s, and listing them was instant.
- **vm-bhyve's manual switch** puts guests on a bridge it neither creates nor destroys. `vm switch destroy` takes it out of `switch_list` and **leaves its `bridge_<name>` line in `system.conf`**, which Jail Deck removes.
- **`ifconfig bridge create name … description … up` isn't atomic,** and an `inet` after those options is refused ("bad value"). Measured: the call failed with the bridge already made, named and described. So the address is a second command, and a failed create destroys what is there.

### Who owns what

Approved by the owner:

1. **Jail Deck creates and owns a bridge per tenant network:** `jdn<i>`, the host's address on it as the gateway, and a vm-bhyve manual switch on it named after the network. Only on `POST /api/networks`, never on its own.
2. **Jail Deck allocates the subnet:** the lowest `/24` of `JAILDECK_NETWORK_RANGE` (default `10.92.0.0/16`) that no network has and no address on the host overlaps. **What the network is, is kept on the host** (JD-011): its name and tenant in the bridge's description (`jaildeck:network=<name>;tenant=<tenant>`), its subnet in the bridge's address.
3. **Jail Deck writes the rules into its own anchor file.** It never edits `pf.conf`. The rules go into the **same file as the default network's NAT, `jaildeck/vmnet`**, so the three lines from JD-040 already load them and the operator adds nothing. With no tenant network, the file is exactly what JD-040 wrote, so a host that set up the default network doesn't see it as changed.

### The rules, per network

```
nat on <egress> inet from <subnet> to any -> (<egress>)
pass in quick on jdn<i> inet from <subnet> to <gateway> no state
block in quick on jdn<i> inet from <subnet> to { <every other VM network>, self } no state
```

Every network's NAT line comes first, then every network's filter rules: **pfctl refuses a file whose translation comes after filtering** ("Rules must be in order"). That was measured, when the first build wrote each network's NAT beside its own rules: the second network to be created failed to load, and the rollback took it back. The default network gets one more rule: `block in quick on vm-<switch> inet from <its subnet> to { <every tenant network> } no state`.

**Checked live, 2026-10-28:**
- Two networks were created through the API, with PF loaded as an operator would load it.
- Each network's guest reached its own jail, its own gateway, the internet and DNS.
- Each was blocked from the other network, both ways, from the other's gateway, and from the default network's gateway.
- The destroy of a network in use was refused, naming its guest and its jail.
- After everything was destroyed, the host's interfaces, `system.conf` and `rc.conf` were as before. **A network's members reach each other**: its ports aren't private, unlike the default network's. That's what a tenant's own instances need.
- **A host filtering bridge members** (`net.link.bridge.pfil_member=1`, see JD-017's amendment of 2026-10-30) may block some of a network's members from each other with its own `pf.conf`. Jail Deck's rules are unchanged by it, and the anchor still keeps networks apart.

### The API

- `GET /api/networks` lists the networks with their `range`; `GET /api/networks/{name}` reads one.
- **`POST /api/networks`** takes a `name` (lowercase, at most 32; `default` is taken) and an optional `tenant` label. It runs, audited:
  1. `create-network-bridge`;
  2. `set-network-address`;
  3. `create-vm-switch`;
  4. `write-pf-anchor`, and `load-pf-anchor` when PF is up.

  **A step that fails takes back the earlier ones,** and the anchor file goes back to what it was: a network without its rules is one others can reach.
- **`DELETE /api/networks/{name}?confirm=`** is refused while anything is on the network: a guest whose configuration names its switch, running or not, a jail whose configuration names its bridge, or any member still on the bridge. The refusal names them.
- A guest joins a network with `POST /api/vms` and `"switch": "<network>"`. A VNET jail joins with its spec's `network.bridge: "jdn<i>"`. Addresses are still given by the client. *Since JD-047, a jail can name the network instead (`network.name`), and Jail Deck picks the address on either.*

### Not yet

- **Jail Deck picking a member's address,** and creating a jail or guest "on a network" rather than on a bridge or switch. *Done in JD-047.*
- **The interface's view of every network** (#128).
- **Inbound connections** (port forwards) to a tenant's instances.

---

## JD-044 — A Guest's Labels: ZFS User Properties on Its Dataset

**Status:** Locked — 2026-10-30. Measured on isengard with a throwaway guest (`capture-vm-labels-induced.sh`). First part of #129.

An automation client finds its jails again from the listing alone, by the ZFS user properties it set on each jail's dataset (JD-023). A guest had nothing like that, so a client that ran both had to remember which guests were its own. This record gives a guest the same kind of label, in the same place, read and written the same way.

### What was measured

- **A guest's dataset is `<datastore's dataset>/<name>`** (`tank/vm/<guest>`), with its disks as volumes beneath it (`disk0`). `vm datastore list` gives each datastore's dataset; a datastore that is a plain directory has none.
- **A user property on that dataset:**
  - can be set while the guest runs;
  - survives a start, a stop and a `vm rename`, because a rename is a `zfs rename`;
  - goes with a `vm destroy`;
  - is inherited by the guest's disks.
- **One `zfs get -r` reads every guest's labels**, so a listing costs one command, not one per guest.
- **A key written into the guest's config with `sysrc -f`** survives too, but **neither `vm info` nor `vm list` shows it**. Reading it back means a file per guest, and vm-bhyve would carry a key it doesn't know. That's why ZFS was chosen.

### What Jail Deck does

- **`GET /api/vms` and `GET /api/vms/{name}` carry `properties`:** the guest dataset's own user properties, with `source` local, so the disks' inherited copies aren't counted twice. Always an object: empty for a guest with no labels, or one in a datastore that isn't on ZFS. **A failure to read them costs the labels, not the listing**; it is logged as a warning.
- **`PATCH /api/vms/{name}/properties`** takes `{"otter:tenant": "acme", "otter:tier": null}`, as JD-023 does for a jail: a string sets, `""` included, and `null` inherits the property away. Only user properties (a name with a colon). It answers the labels the guest carries afterwards. It is audited, and runs whether or not the guest is running.
- **A guest in a datastore not on ZFS is refused with 409**, naming the datastore. There is nowhere to keep the label, and a config key would be the second mechanism this record turned down.

### Not yet

- **The instances view across jails and guests** (search, filter and group by a label, bulk actions): #129's second part, in `docs/UI.md`.
- **A guest snapshot through the API**: JD-045.

---

## JD-045 — A Guest's Snapshot: Taken Running, Said to Be Crash-Consistent

**Status:** Locked — 2026-10-30. Decided by the owner; measured on isengard with a throwaway guest (`capture-vm-snapshot-induced.sh`, and the `vml_snapshot_*` outputs of JD-044's capture). #174.

The Instances page snapshots many instances at once (#129), and a guest had no snapshot in the API. vm-bhyve has one, `vm snapshot`, which refuses a running guest: "must be powered off first (use -f to override)".

### What was measured

- **`vm snapshot -f` on a running guest is `zfs snapshot -r` of the guest's dataset**: the dataset and its `disk0` volume, under one name, at one point in time. Without a name it uses a timestamp; `vm snapshot <guest>@<name>` takes one.
- **`zfs snapshot -r` run directly does the same**, on a running guest: the same two snapshots. The guest stays running (`vm list`, `vm info`, `/dev/vmm`), and vm-bhyve notices nothing.
- **The same name twice is refused by zfs**, with nothing created ("dataset already exists", "no snapshots were created").
- **`vm destroy` takes a guest's snapshots with it.**

### The decision

**A running guest is snapshotted as it is, and the answer says it is crash-consistent.** Owner's decision, from three options:
- refuse a running guest as vm-bhyve does;
- take it and say what it is;
- stop, snapshot, start.

A snapshot of a running guest holds its disks as a power cut would have left them, without what was still in the guest's memory. That is enough to go back to before a change, which is what a bulk snapshot is for. It shouldn't be trusted as a backup. Refusing would make a bulk snapshot of running guests do nothing. Stopping each guest first is a different operation, with a minute's downtime per guest.

### What Jail Deck does

- **`PUT /api/vms/{name}/snapshots/{snapshot}`** runs `zfs snapshot -r` on `<datastore's dataset>/<name>`, through the jail route's own storage call: the same name check, the same audit line (`create-snapshot`), and the same idempotency (JD-016). It answers **201** when taken, and **200 with `existed`** when the snapshot was already there, in which case nothing ran.
- **`consistency`** is `crash-consistent` unless the guest was stopped, read just before the snapshot: running, in its boot loader, suspended, or locked by another host all mean bhyve may be writing. It's `consistent` for a stopped guest, and **left out when the snapshot already existed**, because nobody recorded the state it was taken in.
- **409** for a guest in a datastore that isn't on ZFS, which has no dataset to snapshot. 404 and 400 as for every guest route.
- Directly through zfs rather than `vm snapshot -f`: one code path for jails and guests, and the idempotency and audit come with it.

### Not yet

- Listing, rolling back and destroying a guest's snapshots. A rollback needs the guest stopped and a decision on newer snapshots, as JD-024 made for jails.
- A Snapshots panel on the guest's page.

---

## JD-046 — Token Scopes, and Who Opened a Console and Why

**Status:** Locked — 2026-10-30. Owner's decisions on #155: scopes have their own issue (#178), and a managed host can turn the browser console off.

A console is root on a guest or in a jail. A platform with tenants (Otter Cloud) has to be able to say afterwards who opened one, on whose behalf, and why. Until now, any token could open every console, and the audit recorded only the token or session.

### Scopes

- **A token has a list of scopes** in the state file beside its hash (`scopes`), saying what it may do beyond the plain API. **The only scope is `console`.**
- **A token made before scopes existed has no list, and keeps every scope.** No client breaks on upgrade. The state file keeps the difference as `null` (no list) and `[]` (none), which is why the field has no `omitempty`. A save and a load keep it, tested.
- **A token made since has exactly what it was given**: `jaildeck token add <name> --scope console`, or nothing. Least privilege, so a token for a monitoring script can't open a shell. A scope that doesn't exist is refused at creation, not stored as a typo that grants nothing. `token list` shows each token's scopes.
- **The operator's browser session has every scope**, less the console when `JAILDECK_CONSOLE_UI=off`.
- **A missing scope is 403, naming the token and the scope**, and how to make a token that has it. It's checked before the WebSocket upgrade, so a client reads a plain HTTP refusal and nothing opens.
- **`GET /api/auth/me` answers `scopes`.** The interface offers no console where it would be refused, and says why.

### `JAILDECK_CONSOLE_UI`

`on` by default. `off` keeps the browser session from opening a console, and a token with the `console` scope still opens one. **Anything other than `on` or `off` is taken as off, with a warning**: the switch exists to turn something away, and a typo shouldn't leave it open. Other settings keep their default when they don't parse.

### Who and why

- **`actor` and `reason`**, optional query parameters on both console endpoints. A WebSocket upgrade has no body, and a browser can't set a header on one.
  - **`actor`** is on whose behalf, as the client names them: up to 128 bytes of letters, digits and `-._:@/+`. That fits a platform's user id or an email.
  - **`reason`** is why, in the client's words: up to 256 bytes of printable UTF-8, spaces and any script included, no control characters.
- **Out of shape is refused with 400**, before anything opens. That is how `X-Request-Id` is treated, not sanitised: the values are written verbatim into a line of JSON.
- **They're recorded on `console-open` as `actor` and `open_reason`.** The entry's `reason` already means why a session ended, on `console-close`, so the reason given at open gets a name of its own. `console-close` is unchanged.
- **Jail Deck never requires them.** Requiring a reason is the platform's policy (#155): Jail Deck knows no tenants. The platform's rule holds because only its token has the console scope.

### Not yet

- Scopes on the plain API, such as read-only or per-domain. The model allows them, and none are added.
- Editing a token's scopes. A token is revoked and made again.

---

## JD-047 — A Member's Address: Picked by Jail Deck From What the Host Says Is Taken

**Status:** Locked — 2026-10-30. Owner's decisions on #118's third step. Measured on isengard (`capture-network-addresses-induced.sh`), and checked live there through the API.

Until now a client gave every member of a network its address, and nothing stopped two members from getting the same one. On its own networks (the default one and tenant ones) Jail Deck now picks the address, and refuses one that's taken.

### What was measured

- **An address that has said nothing is not in the bridge's ARP table.** A configured jail that sent no traffic was missing, and the gateway was there, `permanent`.
- **An address that has talked is in the table, with an expiry** of `net.link.ether.inet.max_age`, 1200 s. That includes an address set by hand inside the jail.
- **A bridge that isn't there is exit 1** from `arp -an -i`.

So ARP can't be the record of what's taken; it only adds what no configuration says, while it's recent.

### What is in use

The union of four sources, read off the host at every reservation (JD-011):

1. **Every jail stanza's addresses**: every IPv4 address in `/etc/jail.conf` and every `jail.conf.d` file, comments left out, named after the jail.
2. **Every guest's seed**: the address in each `<datastore>/<guest>/.cloud-init/network-config`.
3. **The gateway, the subnet's own address and its broadcast.**
4. **The bridge's ARP table**: what has talked recently, apart from the permanent and incomplete entries. It's listed as "seen", with no owner.

**If any source can't be read, the create is refused**, and nothing is made. Without that source, the lowest free address is a guess.

### Which address

- **Not given:** the lowest free address from the bottom of the subnet, skipping the gateway, so .2 on a network whose gateway is .1. **409** when none is left.
- **Given:** it must be in the subnet, and not the gateway, the network or broadcast address (**400**). It must be free (**409**, naming the holder: `10.92.1.10 on the network "platform" is in use by jail otter-db`). A prefix other than the network's is 400. A /32 is taken as the network's prefix.
- **The gateway** is the network's when the spec leaves it empty. A gateway given is kept.
- **Nameservers stay the client's.** Jail Deck runs no resolver.
- **IPv6 isn't allocated.**

### When

- **Only on Jail Deck's own networks**: a tenant network, or the default network while its switch has its address. On an operator's bridge or switch, everything stays as the spec says.
- **A jail can name the network**: `network: {"mode": "vnet", "name": "platform"}` in place of `bridge`. **Exactly one of the two.** A jail on a network's bridge (`bridge: "jdn1"`) gets an address the same way. A guest still names a switch: a network's switch is named after the network.
- **A guest on a network** with no `network` field gets the picked address and the gateway. `network` with only `nameservers` keeps those. **`network` without an address on an operator's switch is 400**: there is nothing to pick from.
- **`PUT`, the ensure, compares the address the member already has.** It never picks another: the same spec twice is no difference. An address outside the network is told apart, as `want: an address of <subnet>`.

### One at a time per network

**A per-network lock is held from the read until the stanza or seed is written.** A second create on the same network waits, then reads the first one's address in that file. Networks don't wait for each other. A refusal lets the lock go at once. The lock only covers Jail Deck's own creates; anything else that writes a stanza at the same moment can still collide, as with every other host fact.

### Shown

- **`GET /api/networks/{name}`** and the list have `addresses`: each address in use, its kind (`jail`, `guest`, `seen`) and its holder. `GET /api/networks/default` has them too. **`null` means they couldn't be read, and `[]` means none.** The view itself still answers.
- **The topology** gives Jail Deck's bridges `in_use`, so the Networks page lists them.
- **A VNET jail's address** is read from its stanza's `ifconfig epair<N>b inet …` line, so the jail listing shows it. `jls` has none for a VNET jail.
- **A guest's detail has `address`** from its seed, shown as **Connect to**.
- **The create answers** say `network` and `address`.

### Checked along the way

The jail spec's `ip4`, `gateway`, `interface` and `bridge` were written into the stanza unchecked. **They're now checked for their shape before anything runs**: an address, an IPv4 gateway, an interface name. A value carrying `"; exec.prestart += …` is 400.

**Checked live, 2026-10-30, on isengard:**
- A throwaway tenant network was created.
- A jail by network name got .2; a guest on its switch got .3.
- `PUT` with the same spec, by name or by bridge, changed nothing.
- Refused, with nothing written:
  - a jail asking for otter-db's address on `platform`;
  - the gateway;
  - both `bridge` and `name`;
  - an unknown name, answered with the names there are;
  - a guest asking for the jail's address;
  - an injected `ip4`.
- The views showed both members.
- Destroying the network was refused while they were on it.
- After everything was destroyed through the API, the anchor file, `system.conf`, `rc.conf` and `pf.conf` were as before.

### Not yet

- **IPv6.**
- **Freeing an address** needs nothing: destroying the jail or guest removes its stanza or seed. An address that is only in ARP stays taken until its entry expires.
- **Moving a member** to another address or network.

---

## JD-048 — Inspect: an Instance's Files as the Host Has Them, Read Only

**Status:** Locked — 2026-10-30. Owner's decisions on #127. Measured on isengard (`capture-vm-configuration-induced.sh`), and checked live there through the API.

When an instance misbehaves, the first question is what Jail Deck actually wrote. Until now the answer needed a shell on the host. Jail Deck now shows the files, as they are on disk at the moment they're asked for (JD-011).

### What was measured

- **A guest's directory is `root:wheel`.** Its configuration, its log and its seed's `meta-data` and `network-config` are `0644`, and so is a `user-data` that vm-bhyve wrote from `-k`.
- **A `user-data` given with `vm create -u` keeps its own mode**: Jail Deck writes it `0600` for a console password (#152), and the seed's copy stays `0600`. An unprivileged account is refused it.
- **The first start adds `seed.iso`, `console` and `run.lock`**, and the configuration gains `disk1` for the ISO.
- **`rctl jail:<name>` for a jail with no rules prints nothing and exits 0.**
- **Jail stanzas in `jail.conf.d` are `0644`.**

### What is shown

- **A jail:** its own `jail.conf.d/<name>.conf` and the rctl rules keyed to its name, `GET /api/jails/{name}/configuration`.
  - **A jail with no file of its own** (configured in `/etc/jail.conf`, or nowhere) is answered with the path and `present: false`. `/etc/jail.conf` is the operator's file, and cutting one jail's block out of it would be Jail Deck guessing at its grammar.
  - **Rules that can't be read** (a kernel without RACCT) leave `rules` null and say why in `rules_error`; the file is still shown. No rules is `[]`.
- **A guest:** vm-bhyve's `<name>.conf` and the seed's `meta-data`, `user-data` and `network-config`, `GET /api/vms/{name}/configuration`, from the default datastore. A file that isn't there is listed with `present: false`. `seed.iso`, built from these, is binary and not shown.
- **Each file is cut at 64 KiB** and says `truncated`. What Jail Deck writes is about a kilobyte.
- **Read only.** Nothing is written, and nothing is audited, as for every other read.
- **The same authentication as the other reads.** No new scope: these files are what the API already reports in other shapes.

### Masked

**The value of every `password`, `passwd`, `hashed_passwd` and `plain_text_passwd` key is replaced with `(masked)`**, and `masked` names the keys. A console password's hash is the one secret Jail Deck writes. Bcrypt or not, it can be guessed at offline, and showing it in a browser would put it in more places than the host. SSH keys are public and shown. Jail stanzas are world-readable on the host and are shown as they are.

Masking is the service's, not the adapter's, so the fake host masks the same way and a test of the domain covers it.

### The interface

An **Inspect** panel on a jail's page and on a guest's page, one component for both. It's closed until asked for, so the page reads nothing more. Opened, it reads the host; **Reload** reads it again. Each file is shown under its path with a Copy button. A masked value, a cut file and a missing file are each said in words.

**Checked live, 2026-10-30, on isengard,** through a dev build on :8899 with its own state, against the real jails and a throwaway guest, read only:
- otc-pgc1's stanza matched the file on disk byte for byte, and its three rctl rules matched `rctl jail:otc-pgc1`.
- postgres's rules were `[]`.
- The guest's `user-data` showed `password: (masked)`, and no part of the hash appeared in the answer.

### Not yet

- **Editing any of it.** Changing a jail's limits is `PATCH /limits` (#119); everything else stays on the API that made it.
- **A guest in a datastore other than the default one.**

## JD-049 — Housekeeping: What Nothing Uses, Listed With How to Remove It

**Status:** Locked — 2026-10-30. Decided in #125's implementation, open to the owner's review in its PR. Checked live on isengard, read only.

Templates, images, retained datasets, snapshots and downloaded archives each hold storage, and nothing said which of them nothing uses any more. `GET /api/host/reclaimable` does: read at request time from ZFS and the file system (JD-011), never stored.

### It reads; the existing endpoints remove

The report gives each item the request that removes it, `confirm` included: `DELETE /api/templates/{name}`, `/api/vm-images/{name}`, `/api/retained/{name}`, `/api/jails/{jail}/snapshots/{snapshot}`. There is no bulk endpoint. A removal is that endpoint's, with its refusals and its audit entry, so a template something was cloned from after the report was read is still refused, and housekeeping can't take what another thing depends on. The interface sends them one at a time.

### What counts as unused

- **A template** with no clones and no holds, and not being prepared. One that isn't ready (a preparation that failed) is listed and says so.
- **A VM image** that no guest's disk is cloned from, and not being prepared.
- **Every retained dataset.** Each was kept on purpose, so each is listed, as a reminder that it is still there. The interface removes them one at a time, never all at once.
- **A snapshot of a jail's own dataset older than `older_than_days`**, 30 by default, 1 to 3650. Its size is summed over the jail's datasets with a snapshot of the same name, since the destroy takes them together (JD-024). A child dataset's snapshot alone is not listed.
- **A downloaded archive in Jail Deck's own paths**: `media/<release>/base.txz` and an image source's archive in `<datastore>/.images`. A file an operator put elsewhere, or in an older layout, is not guessed at. No endpoint removes an archive; it is listed so its size is known.

### Other tools' snapshots are never listed

Snapshots named `zrepl_…`, `autosnap_…` (sanoid) or `zfs-auto-snap…` are taken and pruned by another tool. Removing one by hand breaks that tool's replication or its retention, so they are left out and counted in `skipped_snapshots`. On isengard almost every snapshot under the jails tree is zrepl's.

### Sizes

A dataset's `used`, a snapshot's `used`, a file's size: what ZFS or the file system says removing it would give back. Blocks still shared with something else are not counted, so the total is a lower bound, and removing one item can make another's size grow.

### A source that can't be read

Each kind is read on its own. One that fails is named in `problems`, and the others are still listed.

### Not yet

- **Archives' removal.** Preparing a release or an image again downloads it again, so an archive is the cheapest thing to remove, and the one where a wrong path costs most. Left to the operator.
- **A schedule.** Nothing is ever removed without someone asking.

## JD-050 — A Guest's Usage, and the Lists' Trailing Window

**Status:** Locked — 2026-10-30. Decided in #126's implementation, open to the owner's review in its PR. Measured on isengard with a throwaway guest.

### What was measured

A Debian guest with two vCPUs and 1G, idle, then with one and two vCPUs busy, then with 600 MB touched, each over 20 s:

| | bhyve `ps` pcpu | `rctl -u process:` pcpu | CPU time used | `rctl` memoryuse | bhyvectl resident (`vm info`) |
|---|---|---|---|---|---|
| idle | 0.0 | 0 | 0.05 s | 208M | 391M |
| one vCPU busy | 95.5 | 100 | 20 s | 208M | 391M |
| two vCPUs busy | 195.5 | 200 | 40 s | 208M | 391M |
| 600 MB touched | 4.3 | 0 | 0.07 s | 208M | 972M |

- **The bhyve process's CPU is the guest's.** `ps` and `rctl` agree with each other and with the CPU time actually used.
- **The process's resident size is not the guest's memory.** It stayed at 208M while the guest used 600 MB more. Guest memory belongs to the vmm object, which `ps` and `rctl` don't count. bhyvectl's count, which `vm info` prints and Jail Deck already shows on a guest's page, is the one that moved.

### What is reported

`GET /api/metrics` has a `guests` list, one entry per running guest:
- `pcpu` from `ps -o pid= -o pcpu= -p <every guest's pid>`, one call for all of them. This is percent of one core, as a jail's is. `ps` rather than `rctl`, because it needs no accounting and reads every guest at once.
- `memory_resident` from `vm info`, one call per running guest.

A guest whose process ended between the listing and the read, or whose `vm info` failed, carries an `error`, as a jail does. The rest of the report is not affected. A host without vm-bhyve has `[]`.

The memory **grows and doesn't shrink**: the host gives a guest pages as it touches them and doesn't take them back when the guest frees them. It is what the guest costs the host, not what the guest thinks it uses.

The Prometheus endpoint carries the same in its units: `jaildeck_guest_cpu_cores` and `jaildeck_guest_memory_bytes` (JD-033).

### The trailing window is the page's

JD-031 refuses a sampler on the server, and that still holds. The Instances page reads the metrics every five seconds while its tab is shown and keeps the last 24 readings of each running instance in memory: two minutes. Opening the page starts the line, and a reload starts it again. An instance that stops, or can't be read, loses its line, so a restart isn't drawn as continuous with the run before it. Anything longer is Prometheus's job.

Only the usage is read again. A row's state changes when someone acts on it, and the list reloads then.

### Not yet

- **A guest's I/O and network rates.** `vm info` has the counters, so a rate needs two readings, as the host CPU does.
- **Sparklines on the Jails and VMs pages.** The Instances list is the one meant for many.

## JD-051 — Running Without Root: What doas Can and Cannot Narrow

**Status:** Locked — 2026-11-02, A with C as the direction; #156 closed. Proposed 2026-10-30 as the study #156 asks for. Nothing changed on any host. The measurements below are reads, run as an unprivileged account on isengard, plus FreeBSD's own manuals (`doas.conf(5)` from doas 6.4, `zfs-allow(8)`).

JD-001 runs Jail Deck as root. #156 asks whether it could run as a `jaildeck` user that reaches root only through `doas`, for a known set of commands.

### What Jail Deck runs

From the FreeBSD adapter, by command, with what an unprivileged account got on isengard:

| Command | Used for | Unprivileged |
|---|---|---|
| `zfs` (30 call sites), `zpool` | datasets, clones, snapshots, properties | `list` and `get` work; every change needs root or `zfs allow` |
| `service jail`, `jexec` | start, stop, exec, the console's PTY | root (jail(2), jail_attach(2)) |
| `vm` (20) | every guest operation | refused: "virtual machines can only be managed by root"; `/dev/vmmctl` is 0600 root |
| `ifconfig` (11) | bridges, epairs, groups | `-g` reads work; create and destroy need root |
| `pfctl` (6) | Jail Deck's anchors, the firewall view | refused: `/dev/pf` is 0600 root, reads included |
| `rctl` (5), `cpuset -j` | limits, and usage where accounting is on | refused, reads included (`rctl -u`) |
| `sysrc` (7) | `rc.conf`, vm-bhyve's `system.conf` | reads work; writes need root |
| `fetch`, `sha256`/`sha512`, `tar`, `cp`, `mv`, `rm`, `mkdir` | releases and images under Jail Deck's own directories | work with ownership of those directories |
| `pkg -j`, `freebsd-update -b` | preparing templates | root |
| `smartctl`, `devfs rule showsets`, `tcpdump -r` on pflog | disk health, readiness, the firewall log | `devfs` refused; pflog is 0600 |
| `ps`, `sysctl`, `jls`, `dmesg`, `arp`, `route`, `geom`, `glabel` | metrics, readiness, listings | work (`see_other_uids=1`, `unprivileged_read_msgbuf=1` on isengard) |

Beside the commands, it writes files that root later acts on: jail stanzas in `/etc/jail.conf.d`, the PF anchor files, guest configurations and cloud-init seeds, and it opens the guests' nmdm devices.

### What doas can express

A rule is `permit [nopass] user cmd <command> [args <exact arguments>]`. `cmd` without `args` allows **any** arguments, and `args` matches the whole argument list **exactly**: no patterns, no prefixes. The last matching rule wins.

So the rule that would work, `permit nopass jaildeck cmd /sbin/zfs`, is root's reach over every pool (`zfs destroy -r` anything, `zfs set mountpoint=` over `/etc`). And the rule that would be narrow can't name a dataset that doesn't exist yet. The same holds for `vm`, `jexec`, `service`, `pfctl` and `rctl`. Their arguments are names chosen at request time.

The usual answer is a **root-owned wrapper per operation**, such as `jaildeck-zfs-clone <template> <jail>`, that checks its arguments before running the command. Jail Deck already checks every argument in Go before it runs anything. A wrapper set would be that validation again, in shell, as the security boundary, and it would have to keep up with every new command the adapter learns.

### What can be delegated instead

- **`zfs allow`** on Jail Deck's own trees covers create, destroy, snapshot, clone, promote, rename, rollback, hold, release and user properties. **But not the mount**, which every create and clone does: FreeBSD mounts as a user only with `vfs.usermount=1` (0 on isengard), on a mountpoint the user owns, and forces `nosuid` on user mounts. A jail root mounted `nosuid` breaks `su`, `passwd` and `ping` inside the jail.
- **A devfs rule** could give a group `/dev/pf` or the nmdm devices. `/dev/pf` is not scoped by anchor, though: whoever can open it can flush the host's whole ruleset.
- **Group ownership of the files Jail Deck writes** is the one that looks cheap and isn't. A jail stanza can carry `exec.prestart`, which jail(8) runs as root. Whoever can write `/etc/jail.conf.d` can run anything as root at the next start. The same goes for `rc.conf`, which rc(8) sources as shell.

### What it would cost

- One doas rule or one wrapper for every host command, now about thirty-five call sites, with each new feature adding more.
- The package shipping and upgrading `doas.conf` or the wrappers, on a host whose `doas.conf` is the operator's (isengard's is one line, `permit nopass :wheel`).
- Fixtures and fault tests for a refused escalation on every path.
- And the gain is smaller than it looks: a token still does what Jail Deck does, which is jails, datasets, PF anchors and guests. The JD-001 amendments (tokens and sessions are root-equivalent) would still hold in practice, because the operations are root's whichever account starts them.

### Options

| Option | What it gives | What it costs |
|---|---|---|
| **A. Keep JD-001** | nothing new | nothing; the risk stays where JD-001 put it |
| **B. doas rules per command** | a log line per escalation | root-equivalent rules (`cmd zfs`), or a wrapper set that re-does the Go validation in shell |
| **C. Privilege separation:** an unprivileged process for HTTP, sessions, tokens and the UI, and a small root helper on a local socket that only accepts the operations the API already has, typed and checked again | a bug in request parsing, the UI, or a library on the HTTP side no longer runs as root; the helper's surface is the operation list, not a shell | a second process, a protocol between the two, and every operation crossing it; the package installs a user and a socket |
| **D. C, with `zfs allow` for what needs no mount** | snapshots, properties and holds without the helper | two paths for ZFS; the mount still goes through the helper |

### Decided

**A now: Jail Deck keeps running as root (JD-001). C is the direction when the threat model calls for it.** doas (B) doesn't narrow what matters. The commands' arguments are names chosen at request time, and doas matches exact strings. Group-writable configuration is root by another door. C puts the boundary where a bug is most likely, in the HTTP and parsing side, without a rule per command. It is the shape OpenBSD's own daemons use. It should be its own issue, sized after Otter Cloud's operator model is settled. That is the separate question #156 names: whether a platform's operators get system users of their own.

### Not decided here

- Whether Otter Cloud's operators get system users of their own (#156's last point). It changes C's helper: one caller, or several with their own rights.
- The helper's protocol, and whether the console's PTY and nmdm streams cross it or are passed as file descriptors.

## JD-052 — Live State: An Event Stream on Top of the Reads

**Status:** Locked — 2026-11-01, built in #124. Proposed 2026-10-30 as the design note #124 asked for. Timings measured on isengard, read only.

Pages read their state when they open, and poll only while something long runs (JD-008). With several operators and automations acting at once, a page goes stale without saying so. JD-008 left room for server-sent events "on top rather than replacing" polling. This is that.

### What the stream is

**`GET /api/events`, `text/event-stream`, behind the same authentication as every other read.** A session cookie or a token, over TCP or the socket. No new scope: everything an event names, the principal can already read.

**Events are hints, not state.** Each one names what changed, and the client reads it again through the existing endpoints. The API's contract stays the reads; a client that ignores the stream loses nothing but freshness. There is one shape of the truth, not two that can disagree.

```
id: 7f3c-1042
event: operation
data: {"operation":"stop","target":"web","success":true,"request_id":"…"}

id: 7f3c-1043
event: state
data: {"kind":"vm","name":"batch","from":"running","to":"stopped","seen":"observed"}
```

### Where events come from

1. **Jail Deck's own operations, as they are audited.** A wrapper around the audit logger publishes an entry once it is written, never before. The audit log stays the record (JD-011), and an event never claims what the log does not hold. The entry is what `/api/audit` already shows, so nothing new is revealed.
2. **Changes made elsewhere, by comparison.** A `service jail stop` in a shell, or a guest that powers itself off. While at least one client is subscribed, one goroutine reads `jls` and `vm list` every 10 s and emits a `state` event for each difference from its last reading, marked `"seen":"observed"`. Measured on isengard: `jls` under 10 ms and `vm list` 60 ms, so 10 s costs well under 1% of one core. With no subscribers it doesn't run, and its last reading is dropped: derived state, not kept (JD-011).
3. **Progress of long work.** A template's or image's `running` step (JD-008) is already in memory. A step change emits `progress`.

Usage figures are not events. The Instances list reads `/api/metrics` on its own (JD-050).

### Reconnection and missed events

- **Ids are `<boot>-<sequence>`.** `boot` is random per process start; `sequence` counts up.
- **The last 256 events are kept in memory.** A reconnect with `Last-Event-ID` from the same boot, still in that ring, is sent what it missed. Otherwise the first event is `reset`: read everything again. A restart, a long sleep, or a ring that wrapped all land there. The client's answer is a reload, which is what it does today.
- **A heartbeat comment every 15 s**, so a proxy doesn't close an idle stream and a client can tell a quiet host from a dead connection.
- **A slow client is cut off, not waited for.** Each subscriber has a bounded queue. One that fills is closed after a `reset`, so it reloads when it reconnects. At most 32 streams at once; the 33rd gets 503.

### Per connection, rechecked

A stream belongs to the connection, not to a session or a token, and carries the same events for everyone. It is closed when its session expires or its token is revoked, checked at each heartbeat, so a revoked token stops hearing within 15 s. The server's `WriteTimeout` is already unset (JD-014). Middleware must pass `http.Flusher` through, and the request log writes its line when the stream closes.

### The interface

One `EventSource` for the whole app, opened after sign-in. Each store refetches what an event names: a list, a row, a badge. EventSource reconnects on its own, with `Last-Event-ID`. While the stream is down, pages behave as they do now: they read on open and poll during long work. A small "live" or "not live" marker in the rail shows which.

### Not yet

- **A filter on the stream** (`?kind=vm`). Events are small, and a client can ignore what it doesn't want.
- **Webhooks or any delivery off the host.** The stream is for clients that are connected.
- **History.** The audit log is history; the stream is now.

### Answered when built

- **The comparison interval is a fixed 10 s.** At under 1% of one core it needs no setting, and following the subscriber count would make freshness depend on who else is watching.
- **A `state` event is suppressed when Jail Deck's own operation on that name was announced in the same interval.** The `operation` event already says it, and two hints for one change would mean two reloads. The suppression is by name, not by kind, so a jail and a guest of the same name can hide each other's change for one interval. They are reloaded by the operation's event anyway.
- **In the interface, the 2-second poll during long work stays while live.** It is also what moves the elapsed time along. The stream adds what the poll never had: work that someone else started shows up.

## JD-053 — More Cloud Images, and Reading qcow2 Ourselves

**Status:** Locked — 2026-11-01. Owner's decisions on #137: all four distributions, and a small qcow2 reader of Jail Deck's own rather than qemu-img. Measured on isengard, each image booted to SSH through the API.

JD-037 made Debian 13 the one image, because Debian publishes a raw disk in a `.tar.xz` that `tar` in base reads. Ubuntu, Fedora, Alpine and Arch publish qcow2, and nothing in base reads it.

### What the published images are

Read off their headers before any code: every one is **qcow2 version 3, 64 KiB clusters, no encryption, no backing file, no snapshots, no incompatible features**, so compression, where there is any, is zlib.

| Source | Archive | Checksum file | Default user |
|---|---|---|---|
| `ubuntu-26.04` | `ubuntu-26.04-server-cloudimg-amd64.img`, 859 MB | `SHA256SUMS`, `<hex> *<file>` | `ubuntu` |
| `fedora-44` | `Fedora-Cloud-Base-Generic-44-1.7.x86_64.qcow2`, 584 MB | `…-CHECKSUM`, `SHA256 (<file>) = <hex>` in a signed message | `fedora` |
| `alpine-3.24` | `generic_alpine-3.24.1-x86_64-uefi-cloudinit-r0.qcow2`, 202 MB | `<archive>.sha512`, the bare digest | `alpine` |
| `arch` | `Arch-Linux-x86_64-cloudimg.qcow2`, 577 MB | `<archive>.SHA256`, `<hex>  <file>` | `arch` |

Fedora also publishes a `.raw.xz`, but only as its EC2 build; the Generic build is qcow2, and one reader is simpler than two paths. Alpine's generic UEFI cloud-init build is the one named for this.

### The reader

`qcow2.go`, about 200 lines on the standard library: the header, the L1 and L2 tables, ordinary clusters, version 3 zero clusters, and zlib-compressed clusters. **Anything else is refused by name**: another version, encryption, a backing file, any incompatible feature bit (dirty, corrupt, external data, zstd, extended L2). It writes each cluster that holds data at its offset in the zvol, which is fresh and sparse. Holes and zero clusters are left as the zeros it already reads as, so the zvol's `used` is the data, not the disk.

It is tested against what `qemu-img` writes: plain, compressed, version 2, 64 KiB clusters, and a zero-flag cluster, each read back to the same bytes as the raw disk it came from. Each refusal is tested on an edited header. `qemu-img` makes the fixtures (`testdata/qcow2/make-fixtures.sh`) and is never needed by Jail Deck.

**qemu-img was the alternative**: the standard tool, from `qemu-tools`, reported by Host Setup as optional. The owner chose the reader for the lean-dependency rule, and because the published images use so little of the format.

### Checksums

Each source names its checksum file and digest. One reader takes the four forms published. A digest must be the algorithm's length, so a SHA-256 line is never taken for a SHA-512. **The signatures Ubuntu and Fedora publish are not verified.** As with Debian's (JD-037), this guards against a corrupt download, not a dishonest server. Verifying them would mean carrying the publishers' keys and a PGP implementation, which is its own decision. *Amended 2026-11-02: JD-054 made it. Ubuntu's, Fedora's, Alpine's and Arch's signatures are verified.* The SHA-512 recorded on an image is still Jail Deck's own, of the archive it wrote.

### Measured

On isengard, 2026-11-01, through the branch binary on :8899. Each source was prepared, and a guest created from it with 2 vCPUs, 1G and an 8G disk, on Jail Deck's default network, with an SSH key. Each was reached as its default user:

| Source | Prepared (download included) | Boot to SSH | Root filesystem | cloud-init | Admin |
|---|---|---|---|---|---|
| `ubuntu-26.04` | 426 s | 146 s | grown to 6.7G | done | sudo |
| `fedora-44` | 325 s | 91 s | grown to 7.9G | done, degraded | sudo |
| `alpine-3.24` | 72 s | 40 s | grown to 7.5G | done, degraded | doas |
| `arch` | 570 s | 76 s | grown to 7.8G | done | sudo |

All four boot under bhyve's UEFI firmware, read vm-bhyve's NoCloud seed, grow their root filesystem into the disk, and reach the network. "Degraded" is cloud-init reporting a module warning; the keys, the address and the growth were all there, and the cause was not looked into.

### Not yet

- ~~**Signature verification** for the publishers that sign.~~ JD-054.
- **Following a moving release.** Debian's and Arch's URLs follow their latest build. Ubuntu's names 26.04's current build. Fedora's and Alpine's name a point release, which a later Jail Deck moves forward.

## JD-054 — Checking the Publishers' Signatures

**Status:** Locked — 2026-11-02. JD-053 left this open. Keys checked against their publishers' own pages, and every signature form verified with `gpgv` before any code.

A checksum file fetched from the same server as the archive proves the download is whole, not that the publisher made it. A mirror, or anything between it and the host, can serve a matching pair. Four of the five publishers sign, so for those four the check now ends at a key Jail Deck carries.

### What each publisher signs

| Source | Signed | Signature | Key |
|---|---|---|---|
| `debian-13` | nothing; the cloud image directory has only `SHA512SUMS` | none | none |
| `ubuntu-26.04` | `SHA256SUMS` | `SHA256SUMS.gpg`, detached, RSA, SHA-512 | `D2EB4462…7DB87C81`, UEC Image Automatic Signing Key |
| `fedora-44` | the CHECKSUM file, in place | cleartext, RSA, SHA-256 | `36F612DC…6D9F90A6`, Fedora (44), from `fedoraproject.org/fedora.gpg` |
| `alpine-3.24` | the archive | `<archive>.asc`, detached, RSA, SHA-256 | `F26ADFAD…BFFCDF22`, the key alpinelinux.org/cloud names. It is not ncopa's release key, which signs the ISOs |
| `arch` | the archive | `<archive>.sig`, detached, Ed25519, SHA-512 | `656E4C5A…859A9174`, the signing subkey of arch-boxes |

### How

- **The keys are pinned.** Each is a file under `internal/system/freebsd/keys/`, built into the binary, with its v4 fingerprint in the catalog. The fingerprint is computed from the file when it is read, so the two can't disagree unnoticed, and a test loads every key the catalog names. A new key, as Fedora's at each release, arrives with the release that lists it. There is no keyring, trust database, expiry or revocation: a pinned key needs none, and a compromised key is answered by a release.
- **A verifier of our own, as with qcow2 (JD-053).** About 400 lines on the standard library's `crypto/rsa`, `crypto/ed25519` and SHA-2. It reads exactly what the four publishers use: v4 signatures over a binary document or a canonical text, RSA or Ed25519, SHA-256 or SHA-512. Anything else is refused by name. The alternatives:
  - `golang.org/x/crypto/openpgp` is deprecated and has no Ed25519, which Arch uses.
  - ProtonMail's go-crypto is a complete OpenPGP: encryption, keyrings and packet types Jail Deck will never read, to check four signatures.
  - `gpgv` on the host is a package FreeBSD doesn't ship.
- **Where it runs in `Fetch`.** A signed checksum file is verified before the archive is downloaded, so a bad one costs a second. Fedora's digest is read only from the signed part of its file, never from text around it. A signed archive is verified after its checksum matches and before it gets its own name. One that fails is removed, so `fetch -a` doesn't resume it. Either failure is a `502` naming the file and the key.
- **The API says which key.** `GET /api/vm-images` gives each source a `signed_by`, absent for Debian. The prepare hint says the publisher signs nothing when that's so.

### Not yet

- **Debian.** Its cloud images are unsigned. Debian's signed `SHA512SUMS.sign` covers the installer images, not these. If Debian starts signing them, it is a catalog line.
- **Images already fetched** aren't checked again. An archive under its own name was verified when it arrived (JD-037).

## JD-055 — Limited Tokens: Grants Instead of the Whole API

**Status:** Locked — 2026-11-02. Asked for by Otter Cloud.

JD-046 gave tokens scopes, which add to the plain API. Every token still had the whole plain API, which is root's reach in practice (JD-001, JD-051): stop and destroy jails, write PF anchors, create guests. A platform's worker usually needs far less: to read, and to run commands in the jails it manages.

### What a limited token is

**A token made with `--allow` can do only what its grants name.** Everything else is refused with `403`, which says what the token is limited to.

| Grant | Reaches |
|---|---|
| `read` | any `GET`: lists, details, metrics, `/metrics`, the event stream |
| `exec:<property>=<value>` | `POST /api/jails/{name}/exec`, in a jail whose ZFS user property has that value |

```sh
jaildeck token add worker --allow read --allow exec:example:role=cluster
```

- **Deny by default.** The check names what is allowed, never what is refused, so a route added later is out of reach until a grant names it.
- **The label is the selector.** Jail Deck already keeps labels as ZFS user properties (JD-044), and a platform already labels its jails. A name pattern (`otc-*`) would be a second naming scheme to keep in step. A limited token can't change a property, so it can't widen its own grant. An operator who labels a jail is choosing to hand it to every token whose grant matches.
- **No scopes on a limited token.** The console is root inside the jail, the thing limiting a token is for. A `GET` to the console is let through by `read` and refused by the console's own scope check.
- **A jail whose properties can't be read is refused**, not run in. A jail that isn't there is the same `404` anyone gets.
- **A path with escapes in it is refused** for a limited token. The router matches the escaped form and the check would read the unescaped one. A check and a handler that read one path two ways is how they come to disagree.

### Where it is checked

A middleware after `RequireAuth`, on both authenticated groups (`/api` and `/metrics`). The jail's properties come from the jails service through a function the app supplies, so `auth` doesn't import `jails`. `/api/auth/me` lies outside the restriction and answers `allow`, so a client can see what it has.

### What it doesn't do

- **Exec is still root inside the jail.** A leaked limited token reaches the jails its grant matches and what is in them. It no longer reaches the host's other jails, guests, PF or the pools. This is containment, not confinement of what exec can do.
- **Rollback widens.** A Jail Deck older than this ignores `allow` in the state file, so a limited token gets the whole plain API there. The README and the release notes say to revoke limited tokens before rolling back. No old binary can be taught otherwise.
- **More grants when they are needed.** Snapshots (create, list and destroy on matching jails) is the likely next one, as `snapshot:<property>=<value>`. A grant per need, each named, rather than a general policy language.

## JD-056 — Privilege Separation: Where the Cut Goes

**Status:** Locked — 2026-11-02, #206. The design for JD-051's option C. Built with the opt-out and the checks below.

JD-051 kept Jail Deck running as root and named privilege separation as the direction: an unprivileged process for HTTP, sessions, tokens and the UI, and a root process that does the work. This record decides where the line between the two goes.

### What the split can and can't protect

A token or a session is root-equivalent in practice (JD-001, JD-051). It reaches jails, datasets, PF anchors and guests. So the split doesn't protect anything **after** authentication: whoever holds a credential already has the operations, whichever process runs them.

What it can protect is everything **before** authentication. Today a bug in that code runs as root. That code is the HTTP server reading requests from the network, the static files, the login body and the password check, cookie and token parsing, and session lookup. After the split, the same bug runs as an unprivileged `jaildeck` user. It reaches what the API reaches, and no more. The API can't read `/etc/master.passwd`, put a key in root's `authorized_keys`, touch datasets outside Jail Deck's pool, or load PF rules outside its anchors.

That gain is real but bounded, and the cut should be sized to it.

### Three places to cut

| Cut | Unprivileged side | Root side | Size |
|---|---|---|---|
| **1. At authentication** | listener, request id and log, static UI, `/api/auth/*`, `RequireAuth` | the API as it is now, on a Unix socket, trusting the principal the front names | a front, a proxy, a supervisor; the handlers don't change |
| **2. At the services** | everything in 1, plus routing, handlers, JSON | services and adapters, behind a typed call per operation | about 110 service methods to carry across, each with its own encoding |
| **3. At the adapters** | everything in 2, plus services | the FreeBSD adapters | as large as 2, and worse: the front composes primitives, so the order of a create is no longer the root side's rule (JD-030) |

Cut 1 moves all of the pre-authentication code out of root. Cut 2 also moves the post-authentication HTTP and JSON code. But by the argument above, that code is reachable only by someone who already has the operations, so cut 2 costs about ten times as much for little more. The one case where cut 2 adds something is a limited token (JD-055): its holder could, through a bug in a root-side handler, reach more than its grants. That is a narrow case, and the grants are checked again on the root side either way (below).

### Decided: cut 1

**Two processes from one binary.**

- **The root process** starts first. It builds the services and adapters as now and serves the API on a Unix socket, `/var/run/jaildeck/api.sock`. The socket is `0600` and owned by the front's uid, so only the front can connect, and a connection from any other uid is dropped (see As built). It doesn't open a TCP listener, and it doesn't read the state directory.
- **The front** is started by the root process as a child, as the `jaildeck` user (`exec.Cmd` with credentials), and restarted if it exits. It listens on `JAILDECK_HOST:JAILDECK_PORT` as now. It serves the UI and `/api/auth/*`, runs `RequireAuth` against the state directory, and passes everything authenticated to the socket through `httputil.ReverseProxy`. That proxy carries WebSocket upgrades (the console) and, with flushing on, the event stream.
- **The principal crosses as headers** the front sets after authentication. It removes any it was sent: name, kind (session or token), scopes, grants. The root side reads them only from the socket and builds the same context `RequireAuth` builds today. So `Restrict` (JD-055), the scope checks (JD-046), the console's origin check and the audit's principal stay where they are, on the root side. A front that is taken over can name any principal. That is the same as stealing an unlimited token, which is what this record says the split can't help with anyway.
- **One rc service, one pidfile.** The operator's `service jaildeck start|stop|status` doesn't change. The root process owns the front: it stops it on stop, and it logs the front's output to syslog with its own.

**What changes outside the binary.**

- The package creates the `jaildeck` user and group (`nologin`, no home) if they are missing, and leaves them on removal, as ports do.
- The state file becomes the front's uid's, `0600`, in a directory of root's, `0711`. `jaildeck passwd` and `token` still run as root and keep the file's owner on every save. Every start sets it.
- `/var/run/jaildeck` is created by the rc script, owned by root.
- Fake mode (`JAILDECK_ADAPTER=fake`) runs both halves in one process over an in-memory pipe, so development and the tests stay one command.

### As built

- **The opt-out is a switch, `JAILDECK_SPLIT=off`**, not an empty `JAILDECK_USER`. An empty setting means its default everywhere else in the configuration. Anything but `off` is on, so a typo keeps the split.
- **Jail Deck started as root without the user refuses to start**, naming the user and the switch. The package creates the user (#206). Falling back to one process would turn a missing account into running as root again, silently.
- **`JAILDECK_USER` may not be root.**
- **The boundary is the front's uid, never a group** (v0.29.1). v0.29.0 made the run directory and the API socket `root:jaildeck`, and the state file `0640` in that group. But a host's `jaildeck` group may already hold the clients of `JAILDECK_SOCKET` (JD-002), the lab host's did. Any of them could then have connected to the root side's socket, named any principal, and read the credential hashes. So the API socket is created `0600` and given to the front's uid, and the front's recheck socket is root's, `0600`. A connection to the API socket from anyone but that uid or root is dropped, by the kernel's account of who connected (`LOCAL_PEERCRED`), whatever the mode says. The state file is the front's uid's, `0600`, in a directory of root's, `0711`.
- **A state directory holding anything but `state.json` is refused**: it would not be Jail Deck's alone. `jaildeck passwd` and `token` keep the state file's owner when they replace it.
- **The front's descriptors:** the root side opens every listener and hands them over, so the front binds nothing and the operator's socket keeps its owner and mode. A pipe the root side never writes to tells the front when the root side has gone: the front exits on end of file, which needs no signal handling and works the same on any Unix.
- **The recheck (JD-042) is the front's.** A console or an event stream that outlives its request asks the front, over a socket of the front's own, whether the login still holds. Revoking a token closed its open event stream at the next heartbeat, measured.
- **An unknown `/api` path is `401` before a login, not `404`.** The front doesn't know the root side's routes.
- Measured on a lab host, the branch binary with its front as `nobody`: the front ran as `nobody` (in v0.29.0's group-based layout). A principal header sent by a client got `401`. The UI, the API, `/metrics`, exec and the console's WebSocket all worked through the front, and a limited token was refused the same things as before, the escaped path included. A token added while it ran worked at once. A front that was killed was back within a second. Stopping the root side stopped the front.

### What it costs

- A second process to supervise, and a socket hop per request. The hop costs microseconds against commands that take milliseconds to seconds.
- A trust boundary that is a few headers. It needs tests that a header sent from outside is dropped, and that the root side refuses a request without one.
- Packaging: a user, ownership of the state directory, an upgrade step. A rollback to an older release runs as root again and reads the same files, so rolling back needs nothing.

### Not decided here

- **Whether Otter Cloud's operators get system users of their own** (#156's last point). Cut 1 has one caller, the front, so the answer doesn't change this design. It would change cut 2, if that is ever wanted.
- **Cut 2 later.** It stays possible on top of cut 1: the socket protocol would change, not the processes.
- **Dropping more from the root side.** For example, Capsicum for the front, or reading `/dev/pf` through a narrower helper. Those are separate steps, each with its own measurement.

## JD-057 — A Snapshot Grant: Named Snapshots in Labelled Jails

**Status:** Locked — 2026-11-02. Asked for by Otter Cloud.

JD-055 named snapshots as the likely next grant. A platform's backups take snapshots before an upgrade or a risky step, and on a host without a replication tool they keep an hourly and a daily schedule. Without a grant, that means a token with the whole API, which a limited worker token exists to avoid.

### The grant

```sh
jaildeck token add backup --allow read --allow 'snapshot:backup-*@example:role=cluster'
```

`snapshot:<pattern>@<property>=<value>` reaches `PUT` and `DELETE /api/jails/{name}/snapshots/{snapshot}`, for a snapshot whose name matches the pattern, in a jail whose ZFS user property has that value. Listing is `read`'s.

- **The pattern is the point.** A token that could destroy any snapshot on the jail could destroy the replication tool's and the operator's. Those are the snapshots to restore from after the very leak a limited token is for. So the token takes and destroys only names that match: a literal name, or a prefix ending in `*`. `*` alone is refused, because it would undo the reason for the pattern. Creating is held to the pattern too, so the token can't make snapshots under another tool's naming scheme, which that tool might then manage or prune.
- **`@` separates the pattern from the label.** A ZFS snapshot name can't hold one, so the first `@` is always the end of the pattern.
- **Jail level only.** The jail route is recursive and atomic: one snapshot of the root and every child at one point in time (JD-007, JD-024), which is what a backup wants. A dataset's own snapshot routes aren't reached. A client that needs them can ask.
- **No rollback.** Rolling back rewrites a jail's data. On a shared cluster it rewinds every tenant at once. It stays with a token that has the whole API.
- **The name is checked before the jail is read**, since it needs nothing from the host. A path with escapes is refused, as for exec (JD-055).

### What it doesn't do

- **A leaked token can still destroy the snapshots its own pattern names.** That comes with a token that keeps its own retention. The snapshots that matter after a leak are the others.
- **No record of who made a snapshot.** A ZFS user property on each snapshot could say so, and the grant could check it. The name is what the platform already controls and what an operator reads in `zfs list`, so the pattern is the simpler rule to see and to reason about.

## JD-058 — The Package Rotates the Audit Log

**Status:** Locked — 2026-11-02.

JD-011 put the audit log in `/var/log` and accepted that `newsyslog` would rotate it, and the README told the operator to set that up. Nothing did, so on a host where nobody read that line the log grew without end, and every filter on `GET /api/audit` scans the whole file. Production defaults shouldn't depend on it.

### What ships

```
/var/log/jaildeck/audit.log    root:wheel     600   10     10240  *     BJN
```

- **By size, not by date.** A host's rate depends on what drives it: an unattended worker writes far more than an operator. A size bound is what keeps the scan's cost fixed. A full 10 MB file, about 50,000 entries, took a quarter of a second to filter on a laptop.
- **Ten files, compressed.** Up to 110 MB of entries before the oldest goes. An audit trail is worth keeping, and it compresses well.
- **`B`,** because the file is JSON lines and `newsyslog` would otherwise write a text message into it.
- **`N`,** because there's nothing to signal: `Log` opens the file for each entry (JD-011). The lifecycle test rotates under a running service to prove it.
- **`0600`,** the same as the log itself. It records every command Jail Deck ran.

### A config file the package owns, marked `@config`

The log stays the operator's. The rule for rotating it is the package's, since it has to arrive with the package to do any good. Retention is the operator's to change, so a plain file wasn't enough: an upgrade would silently undo a longer retention, and the oldest evidence would go with it. Measured with pkg 2.8.4:

| What ran | An edited config |
| --- | --- |
| `pkg upgrade` | kept |
| `pkg add`, `pkg add -f` | replaced, the edit kept as `jaildeck.conf.pkgsave` |
| `pkg delete` | removed |

`.pkgsave` doesn't match `newsyslog`'s `[!.]*.conf`, so a saved copy is never read as a second rule. `@sample` would keep an edit in all three, but it's a ports framework keyword that `pkg create` doesn't have here, and writing the same logic as install scripts is more than this needs.

### What it costs

- **`GET /api/audit` now loses history on every host,** at each rotation, with nothing in the response to say so. JD-011 accepted this; the difference is that it now happens by default. Reading the rotated files would make every filter slow again, which is what this is for.
- **Only the default path is covered.** `JAILDECK_AUDIT_LOG` elsewhere needs a line of its own. A missing file is skipped silently, so a host using another path gets no rotation and no complaint.

## JD-059 — Tenant Networks Are Recorded and Put Back at Boot

**Status:** Locked — 2026-11-08.

JD-043 kept a tenant network on the host and nowhere else: its name and tenant in the bridge's description, its subnet in the bridge's address. That holds while the host is up. The bridge is made at runtime, though, and a reboot takes it (#225). Then `GET /api/networks` answered no networks, and every VNET jail on one failed to start, its `exec.prestart` stopping at `ifconfig <bridge> addm` and leaving its epair behind. Someone had to rebuild each bridge by hand, with the right name, description and gateway.

### A record, kept beside the anchor file

`networks.json` in `JAILDECK_PF_ANCHOR_DIR` keeps each network's name, tenant, bridge and gateway with its prefix: what it takes to make the bridge again.

- **The bridge stays the truth while the host is up** (JD-011). Every read is still off the bridges. The record only matters at boot, and to say which network has lost its bridge.
- **It follows the host.** Creating a network writes it with the bridge and its address, before the switch, and a create that fails later takes it back. Destroying a network removes it. The service brings it up to the host at every start, which is how a host whose networks were made before the record gets one. A network on the host replaces whatever the record said about its bridge.
- **Beside the anchor file, not in the state directory.** The state directory holds the credential alone, and the front can pass through it (JD-056). The anchor directory is Jail Deck's, written as root, and its other file is also read at boot.
- **Written whole.** Through a file beside it, synced and renamed over it: the record is read after a power cut, so a half-written one would fail the very boot it's for.
- **Checked when it's read.** Bridge, name, tenant and gateway go on `ifconfig`'s command line. An entry that isn't a `jdn<i>` bridge, a network name, a tenant label and an IPv4 address with its prefix refuses the whole file.

### The boot step

`rc.d/jaildeck_networks` (`REQUIRE: NETWORKING syslogd`, `BEFORE: jail vm`) runs `jaildeck networks restore` once, and sends what it prints to syslog as well as the console. That makes each recorded bridge the host doesn't have, with its description and gateway, through the same adapter calls and audit entries as a create from the API.

- **A bridge that's there is left alone**, so the step can run again. One that's there with another description is someone else's: it's reported and not touched.
- **A failed bridge is destroyed again**, as a failed create is, and the others are still tried. The step exits non-zero, and the boot goes on.
- **It needs no service running and no credential**, like `jaildeck init`. It reads the same env file the service does.
- **It's on whenever the service is.** `jaildeck_networks_enable` defaults to `jaildeck_enable`, and `NO` leaves the bridges to something else.
- **The switch and the rules need nothing.** vm-bhyve keeps a manual switch in its configuration, and PF loads the anchor file at boot, before the bridges exist, and applies it once they do.

### A missing network keeps its place

While its bridge is missing, a recorded network is listed under `missing` in `GET /api/networks`, and the service warns about it at start. A new network takes neither its bridge nor its subnet nor its name, or the restore would collide with it. It can still be destroyed: its switch and its record go, and there's no bridge to take.

### What it doesn't do

- **`rc.conf` was considered and left out.** `cloned_interfaces` and `ifconfig_<bridge>` would bring the bridges back with no script, but the package has never written `rc.conf`, and the lifecycle test checks that it stays the same.
- **No leftover epairs are cleaned.** At boot there are none yet. They come from a jail start that failed, and this step runs before any.
### What the reboot test found

The service's own script came before `syslogd` at boot, so whatever Jail Deck logged while starting after a boot was lost, the missing network's warning along with the rest. `rc.d/jaildeck` now requires `syslogd` too, and the lifecycle test checks that both scripts come after it.

With the lines arriving, the test found the service starting before the boot step and warning, at every boot, of the network the step was about to restore. The service now requires `jaildeck_networks`, which only orders the two: the service still starts with the step switched off.

## JD-060 — A Jail's Files Are Read, Never Run

**Status:** Locked — 2026-11-17.

#229 shows each jail's and template's FreeBSD userland and how far it is behind the host's. A jail's userland is its own copy, cloned from a template, so updating the host leaves every jail where it was. The version is written in `bin/freebsd-version` inside each tree, a shell script that `freebsd-update` rewrites when it updates that tree.

That makes this the first time the root process looks inside a jail's files from the host. The script belongs to whoever is root in the jail, so the rule is worth stating once, for this and for whatever reads a jail's files next.

### The rule

- **Never run anything from a jail's tree as the host.** Running `<jail>/bin/freebsd-version` from the root process would hand the jail's root the host: they can put anything in that file. The host's own `freebsd-version` (in the base system, owned by root) is the only one that runs, for the installed kernel (`-k`).
- **Read through `os.Root`.** Path resolution stays inside the tree. A `bin` or a `freebsd-version` that is a symlink out to the host is refused, not followed. A relative one that stays inside is followed: a jail is free to lay out its own files. An absolute one is refused even when the jail means a file of its own, because read from the host it names the host's file. `os.Root` refuses every absolute link, and the version is then unknown.
- **Open non-blocking, and only a regular file.** A FIFO in its place would hold the listing until someone wrote to it. A device could hand back anything.
- **A bounded read.** At most 64 KiB, where the script is about 4 KiB.
- **Only what's needed, checked against its shape.** The `USERLAND_VERSION="…"` line alone, and only when its value looks like a version (`^[0-9]+\.[0-9]+-[A-Z]+(-p[0-9]+)?$`). Anything else is unknown, never a guess. The value goes nowhere but the response and the metrics: it is never put on a command line.

### What "behind" means

- **Compared with the host's userland only.** That needs no network, gives the same answer every time and needs no table of versions in Jail Deck that goes out of date. Comparing with what FreeBSD has published is a later question.
- **Only within a release.** A 14.3 jail on a 15.1 host is `other-release`, not behind. A template prepared after the host was last updated is `ahead`.
- **The kernel is shared.** A jail runs on the host's kernel, so only its userland is judged. For the host, an installed kernel that isn't the running one is `reboot_pending`: the update is on disk and not in effect.
- **Unreadable is unknown, and never fails a listing.** A jail with no path, a missing file or a refused one shows `unknown`. `/metrics` leaves such a jail out of `jaildeck_jail_userland_behind`, so an alert on it never fires or clears on a guess.

### What it costs

- **A file read per jail and template per listing,** and one `freebsd-version -k` per listing. The dashboard reads the versions at most once a minute.
- **Stopped jails are read too.** Their files are there, and a stopped jail is started one day. That means the host opens files a jail controls even while nothing runs in it, which is exactly what the rule above is for.

### A template is read at its `@base` (added 2026-11-18, #251)

A jail is cloned from a template's `@base` (JD-007), so that's what a template's userland and packages are judged by: `<mountpoint>/.zfs/snapshot/base`, for this check and for the package audit (JD-061). A template still being built has no `@base` and no clones, and its live tree is read. Reading the live tree had hidden a real case: a release template updated in place with `freebsd-update -b` read as one patch behind, while its `@base`, and so every new clone, was four behind. `.zfs/snapshot` is readable with the default `snapdir=hidden`, and through a read-only snapshot `pkg` as `nobody` reads the package database just as it does a live tree.

## JD-061 — What a Jail Controls Is Parsed by Nobody

**Status:** Locked — 2026-11-17.

#230 audits every package on the host, in every jail and in every template against the host's vulnerability database. A jail's package list is in its own `var/db/pkg/local.sqlite`, a SQLite database that belongs to whoever is root in that jail. JD-060 could read the one line it needed itself, in Go, through `os.Root`. A package list can't be read that way: only `pkg` and SQLite read that file, and both are large C parsers that the jail's root can hand a file crafted against them.

### The rule

- **What a jail controls and Jail Deck can't parse itself is parsed by an unprivileged process.** Every `pkg` that opens a jail's database runs as `nobody`, with no supplementary groups. A crafted database that finds a bug in `pkg` or SQLite gets `nobody` on the host, not root. `system.Command` has a `Credential` for this, and the runner sets the child's groups to that list alone, so wheel and operator are dropped rather than inherited.
- **`pkg -r <root>`, not `pkg -j <jail>`.** `-j` confines `pkg` to the jail but runs it as root inside it, and only in a running jail. `-r` reads a stopped jail and a template the same way. Run as root, `pkg -r` also writes SQLite's `-shm` and `-wal` files into the tree it reads, a template included. Measured on FreeBSD 15.1 with pkg 2.9.0: run as `nobody`, it writes nothing, even where no `-shm` exists yet.
- **What comes back is data, checked against its shape.** `pkg query '%n\t%v'` gives a name and a version separated by a tab, so neither has to be split out of `name-version`. A name or version not shaped like one (`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`, `^[A-Za-z0-9][A-Za-z0-9._,+]{0,63}$`) is skipped and logged, never passed on. The rest go to `pkg audit` as separate arguments, after `--`, never through a shell. A list over 10,000 packages is refused.
- **`pkg audit` is never given an empty list.** Given no names, it audits the host's own packages. A jail with no packages would be reported with the host's vulnerabilities. A tree with no packages is clean without an audit, and the adapter refuses an empty list as well.
- **A failure is never "nothing found".** `pkg audit` exits 1 both when it finds something and when the database is missing, so the exit status decides nothing. Output without `pkg_count` is an error, and a tree that can't be listed or audited is `unknown`.

### What it is, and isn't

- **An aid for jails kept honestly, not a detector of a compromised one.** A jail's root can rewrite its own package list, so what the audit finds is what that jail lets it find. It catches the database server left a minor version behind, and the template every new jail is cloned from: what an operator forgets.
- **One database, the host's.** `/var/db/pkg/vuln.xml`, which the daily security run fetches (`security_status_pkgaudit_enable`, on by default). A jail's own copy is usually missing or old, because nothing refreshes it. Jail Deck never fetches the database. A missing one makes every tree `unknown`, and one over three days old is `stale`.

### What it costs

- **About 0.2 s per tree with packages.** Measured on FreeBSD 15.1: a host of a few hundred packages plus six jails and templates took 1.2 s in all.
- **A timer, not a request.** It is the first thing the root side does on its own: an audit at startup, then a `stat` of the database every 5 minutes, with an audit when the database has changed or the last audit is an hour old. Requests and scrapes read the published result. A jail created since the last audit is `unchecked` until the next one. **A template is the exception** (#257): one sealed by a prepare, derive or refresh is audited on its own straight away, in the background, so the result of a refresh is visible at once. It waits for a full audit already running rather than running beside it. A full audit lists the templates when it starts, and one that finished after would otherwise publish a snapshot without the new template.

## JD-062 — Replication Is Read from zrepl's Cursors

**Status:** Locked — 2026-11-17.

#247 shows how long ago each dataset a zrepl job replicates last reached the other side. ZFS replication status had been deferred since the original scope; it came back when jails' data started to be backed up by zrepl on the reference host, where a replication that stopped would show nothing until a restore found an old copy.

### The source

- **zrepl's replication cursors, not `zrepl status`.** zrepl keeps a bookmark on the sending side of every filesystem it replicates, one per job: `<fs>#zrepl_CURSOR_G_<guid>_J_<job>`. A bookmark keeps the creation time of the snapshot it was made from, so the cursor's creation is the time of the newest snapshot known to have reached the other side. It covers a push job and a source job that another host pulls from, which the sending host can't otherwise know about.
- **`zrepl status --mode raw` describes the current attempt**, not when each filesystem last succeeded, and needs the root-only control socket. Measured: about 220 KB of JSON for 26 filesystems. It would add errors (a failed step, a plan error) but not ages, so it's left for later, as a complement.
- **Bookmarks, not snapshots.** One `zfs list -H -p -t bookmark -o name,creation` over every pool: 0.03 s on the reference host, where listing its roughly 2,000 snapshots took 2.8 s. It needs neither zrepl's configuration, which is root-only, nor its socket, and works unprivileged.
- **Only the versioned cursor.** zrepl before 0.3 used `zrepl_replication_cursor`, which names no job. It isn't read.

### What it shows, and doesn't

- **Ages, no threshold.** How old is too old depends on the job's interval, which lives in zrepl's configuration. Jail Deck shows ages without colouring them, and the metric is a Unix time for an alert in Prometheus, as the vulnerability database's is (JD-061).
- **A failed read is `unknown`, and drops the last answer.** Ages computed from an old read would look current. The last-read time stays at the last success, so `time() -` it catches a read that keeps failing.
- **No cursors is `none`.** zrepl isn't replicating from this host, or hasn't finished a first replication. The dashboard has no card then. A dataset zrepl is configured to replicate but never has is not listed: without its configuration, Jail Deck can't know it should be.
- **A job removed from zrepl's configuration leaves its cursors**, and they keep ageing. That's shown as it is: the cursor is the operator's to destroy.

### What it costs

A timer of its own on the root side: a read at startup, then every minute. Requests and scrapes read the last result.

## JD-063 — A Template Is Refreshed into a New One

**Status:** Locked — 2026-11-18.

#252 lets a template catch up with its release's patch level and its packages' fixes. A template's userland and packages stop at the day it was sealed, and every jail cloned afterwards starts there. On the reference host, a release template was patched in place and snapshotted under another name; `@base` was left as it was, and a template derived from it later got the old userland. #251 makes that visible; this makes it fixable.

### The rule

- **A refresh builds a new template; it never changes one.** A copy of the parent's `@base` (a clone until #258, below) is brought to the release's current patch level with `freebsd-update -b` and has every package upgraded with `pkg -c <root> upgrade -y`, then it is marked and sealed as `@base`. The parent and every jail cloned from it are unaffected, the parent is the way back, and the name is the caller's.
- **Running jails are never patched in place.** `freebsd-update -j` or `pkg -j upgrade` in a running jail restarts services when it chooses, can leave configuration merges half done, and leaves a jail that matches no template. A jail moves onto a refreshed template with `reclone`, which keeps its child datasets. Jail Deck doesn't decide when that happens: the orchestrator does for its jails, and the operator for the rest.
- **Only a tree Jail Deck built is refreshed.** The refresh runs `freebsd-update` and `pkg` as root on the tree, and `pkg` runs the packages' own scripts in the chroot. That is acceptable for a tree extracted from `base.txz` or built with `pkg -c`. It is not acceptable for a template promoted from a jail, whose tree is whatever that jail's root left in it (JD-061).

### How a template was made is recorded in ZFS

Nothing about a template was stored (JD-011), and a template promoted from a jail takes over the jail's origin, so it reads exactly like a derived one. So every template Jail Deck makes gets a user property, `jaildeck:built`: `release`, `derived`, `refreshed` or `jail`. It is set before `@base`, so a ready template always says. A clone doesn't copy its origin's user properties, and templates have no endpoint that edits properties, so only Jail Deck or the operator, with `zfs set`, can set it.

**A template without the property is refused, not guessed at.** Templates made before this have none. The operator marks each once, after checking how it was made, which is a deliberate act rather than a default.

### Measured

On FreeBSD 15.1, a derived PostgreSQL template at p2:
- `freebsd-update -b <root> -d <workdir> --currently-running 15.1-RELEASE --not-running-from-cron fetch install` took it to p7 in 3.6 to 9 minutes, depending on the mirror. It changed 6,800 files and wrote 92 MB with the work directory outside the tree (224 MB with it inside). There were no prompts and nothing to merge: in a template, `/etc` is untouched since extraction, and only the CA bundle changed.
- The plain release works as `--currently-running` on an already patched tree, as it does on a fresh one (JD-007).
- `pkg upgrade` upgraded 2 packages in 35 s, and the vulnerable packages went from 5 to 4. The rest had no fixed version yet.
- `freebsd-update` installs the latest patch for the release, which can be newer than the host's. The versions check then reads the template as `ahead`. A specific patch level can't be asked for.

### Not in scope

Crossing releases (`freebsd-update upgrade -r`, with merges), refreshing on a schedule, and moving jails onto a refreshed template automatically.

### Amended: a copy, not a clone (#258, 2026-11-18)

As first built, a refresh cloned the parent's `@base`. ZFS won't destroy a snapshot that has clones, so a template that had been refreshed could never be removed, even with every jail moved off it. Every refresh added a link to the chain, and retiring an outdated template, the reason for refreshing at all, became impossible. `zfs promote` doesn't fix it: the promote would move the parent's `@base` onto a dataset that will have its own `@base`, and ZFS refuses the clash.

So a refresh now copies:
- **`zfs send <parent>@base | zfs receive <new>@refresh-copy`, then the received snapshot destroyed.** It's a plain send, with no `-p`, so no properties come across and the copy inherits its mountpoint like any other template. The receive has no `-F`, so an existing name is refused. The received snapshot is never called `@base`: a template is ready only once a refresh has sealed it.
- **The parent is recorded in `jaildeck:refreshed-from`.** A copy has no origin to read it from, and the listing uses it as the parent.
- **The pipe runs without a shell.** A `Command` can name another as `Into`, and the runner joins the two with an OS pipe. A writer killed by a broken pipe is not the cause: the reader that left is.
- **The cost is the space of a whole template per refresh.** Jails cloned from the new template still share its blocks. Measured on throwaways, the copy itself takes seconds.

**Derive still clones.** A derived template is its parent plus packages, so the shared blocks are the point. Its chain is also one link deep and clears itself: once the derived template has been refreshed and its jails have moved, it can be removed, and then so can its parent.

Templates refreshed by v0.35.0 are clones. Nothing in Jail Deck converts them. One that no jail is cloned from yet can be removed and refreshed again.

### Amended: one update per release, and no autoremove (#264, 2026-11-18)

Two refreshes of one release, started a minute apart on the reference host, showed what the first design missed.
- **`freebsd-update` takes no lock, and every template of a release shares its work directory** (`<media>/<release>/freebsd-update`). The second run broke the first, which exited 1 a minute and a half in, and itself took 21 minutes instead of about 4. Updates of one release now take turns, behind a lock per release shared by prepare and refresh. The one waiting says so in its step. A work directory per template would avoid the wait, but at the cost of downloading the same patches once per template.
- **`freebsd-update` reports its failures on standard output,** so its audit entry read "exit status 1" and nothing else. When a template stage's standard error is empty, the entry now carries the last lines of its standard output.
- **A removed template's audit result is dropped with it.** Before, a template made later under the same name showed the old one's result until the next full audit.

**Orphans aren't removed.** The upgrade left gcc12-devel, binutils, gmp, mpc and mpfr in a PostgreSQL template, marked automatic, with nothing depending on them. `pkg -c <root> autoremove -n` on a copy of that template proposed removing those five, **and `postgresql18-server`, which was installed explicitly, along with its `llvm19`**. A refresh that ran it would have sealed a database template without its server. Until it's understood why, a refresh removes nothing: an unwanted package costs space and attack surface, but a missing one breaks every jail cloned from the template.


### Amended: a refreshed template's parent is superseded (#259, 2026-11-18)

Once a template has been refreshed, the old one is known to be outdated. It stays while jails are cloned from it, and until now nothing stopped the next jail, derive or refresh from using it. The page showed it as behind, but an API caller never looks at the page.

- **A successful refresh marks its parent superseded,** in `jaildeck:superseded-by=<new template>`, set after the new template is sealed. A refresh that fails leaves the parent unmarked. The operator can set the mark by hand, and clears it with `zfs inherit jaildeck:superseded-by <dataset>`.
- **A superseded template is refused as a source:** a new jail, a reclone onto it, a derive or a refresh answers 409, names the replacement, and runs nothing. When the replacement has itself been superseded, the answer follows the marks to the newest. Jails already cloned from it are not affected, and listing, removal and the dependents view work as before.
- **Read on every request,** so clearing the mark lifts the refusal at once, without a restart. An unreadable property is not a refusal: the mark guards against habit, and a failed read should not turn into an outage.
- **Refused rather than warned about.** A platform that names a template in its own configuration would go on creating jails from the outdated one indefinitely, and a warning in an API response is never read.
- **Shown and measured.** The listing carries `superseded_by`. The UI shows a "superseded by" badge linking to the replacement, leaves superseded templates out of every source picker, disables Refresh with the reason, and says, once nothing is cloned from it, that the template can be removed. `jaildeck_template_superseded{template,superseded_by}` is 1 for a superseded template and 0 for every other.

Templates refreshed before this are not marked. The operator marks their parents once, by hand, when whatever creates jails from them has moved to the new names.

### Amended: explicit packages kept, orphans reported (#264, 2026-11-18)

The orphans above could not be reproduced. A later refresh of the same parent upgraded two packages and pulled in nothing, and `pkg autoremove -n` on a copy of it proposed nothing; `postgresql18-server` was explicit in both. The earlier template and every copy of it were gone, so how the server came to be proposed is unknown. The likeliest cause is a quarterly repository that changed between the two runs.

So a refresh now guards the one way a later autoremove could take a package installed on purpose, and reports what it would take:
- **Explicit packages are kept explicit.** The packages installed on purpose are read before the upgrade (`pkg -c <root> query -e '%a == 0' %n`) and again after it. One that was explicit and no longer is gets `pkg -c <root> set -y -A 0 <pkg>`, audited as `restore-explicit`. A refresh that cannot read the list stops before the upgrade, audited as `read-packages`; one that cannot restore a package (because the upgrade removed it, say) stops unsealed.
- **Orphans are reported, never removed.** The packages installed as a dependency that nothing depends on (`%a == 1 && %#r == 0`) are recorded in `jaildeck:orphans` on the new template, which audits as `set-properties`, and shown on its page. A failed read costs only the report.

Derive is not guarded: it installs into its parent's clone and upgrades nothing.

### Amended: a removed template's name is not suggested again (#268, 2026-11-18)

A refresh suggested `<name>-YYYYMMDD`, so a refresh removed and redone the same day suggested the removed one's name. The new template is a full copy with no snapshot in common with the old one, and a replication tool that already received the old one under that name cannot continue it: on the reference host zrepl stopped replicating both templates ("no common snapshot") until the stale copies were destroyed on the backup side. Jail Deck never touches the backup side.

- **Removed names are recorded in ZFS,** in `jaildeck:removed-templates` on the templates parent dataset (`<pool>/jails/templates`), oldest first, at most 32. The parent is the one dataset that outlives its templates, and it keeps the rule that a template's state lives in ZFS (JD-011). The state directory was not an option: it holds the front's state file alone (JD-056). The templates beneath inherit the property; every property here is read locally, so none of them claims it.
- **The template detail carries `removed_names`,** and the refresh form suggests the first of `-YYYYMMDD`, `-YYYYMMDD-2`, `-YYYYMMDD-3`… that no template has and none had.
- **A removed name can still be chosen,** with a note saying why the backup may stop replicating it.

## JD-064 — Grants for Guests and Tenant Networks

**Status:** Locked — 2026-12-18, #297. Asked for by Otter Cloud, for its VM milestone.

A platform's worker that makes guests for its customers needed a token with the whole API, which reaches every jail, PF and the pools. JD-055 is about not handing that out. Two more grants, one need each, as JD-055 says:

```sh
jaildeck token add worker --allow read --allow vm:example:role=tenant-vm --allow network:example:role=tenant
```

| Grant | Reaches |
|---|---|
| `vm:<property>=<value>` | `PUT /api/vms/{name}` for a guest that carries the label, and its start, stop, restart and `DELETE` when it already does |
| `network:<property>=<value>` | `POST /api/networks` for a network that carries the label, and `DELETE /api/networks/{name}` when it already does |

### What it decides

- **A label is set when the thing is made, and the grant says which.** A guest's labels were a `PATCH` after the create, and a network had none. A token that could `PATCH` could widen its own grant, so it can't, and the create carries its labels instead: `properties` on the guest's spec and on the network's request. A limited token's create must carry its grant's label. It isn't added silently, so the request says exactly what is made. Other labels can go beside it; they are the client's own business (JD-011).
- **A guest is labelled right after `vm create`**, before its NIC, its disk or its start. If that fails, the guest is destroyed, as any other failed step does (JD-038). There is never a guest the grant made and can't reach again.
- **`PUT` is the only create.** It's idempotent, so the retry after a timeout is safe. `POST /api/vms` stays out of reach. A `PUT` on a guest that is already there must find the label on it, and must still carry it: a `PUT` that drops it is refused, not read as asking to remove it. Nothing a `PUT` does changes an existing guest anyway (JD-041). Differing labels are reported, as every other field is: only those the request names, since one the operator added later belongs to the guest.
- **A guest's NIC goes only on a network the token's network grants reach.** Otherwise a leaked token could put a guest on the default network, or on another platform's, and reach whatever is there. With no network grant, a guest has no NIC. The default network is in no grant.
- **A network keeps its labels in its bridge's description**, as it keeps its name and tenant (JD-043), and in the record (JD-059), so a restore puts them back. The host is still where a network is read from (JD-011). The description is `jaildeck:network=<name>;tenant=<tenant>;<property>=<value>...`. A property's name has a colon and "tenant" doesn't, so they can't be read as each other. Names and values are narrowed to what the description keeps as written: no `;`, no `=` in a name, no whitespace. There are at most 8 properties of at most 128 bytes each, well inside `net.ifdescr_maxlen`. A description an earlier Jail Deck wrote reads as having no labels.
- **"Destroy when unused" needed nothing new.** `DELETE /api/networks/{name}` already refuses a network that any guest's configuration names, any jail's configuration names, or any interface is a member of (JD-043).

### Where it is checked

The grant check runs before the handler and reads only the path (JD-055). For the two creates, what it allows depends on the body. A check that read the body too would be a second reading of the request, which is how a check and a handler come to disagree. So the check leaves a **confinement** in the request's context: the grant's labels, and for a guest, which switches it may use. The service holds the body against that confinement once it has read it, before anything runs. The confinement can only refuse; a request without one is confined by nothing. Start, stop, restart and destroy are checked the way exec is: the guest's labels are read by name, an unreadable label set matches nothing, and a guest that isn't there is the same `404` anyone gets.

**Checked on isengard**, 15.1-RELEASE-p7, on 2026-12-18. A branch build ran on its own port beside the live service, with its own state, audit log and network record. With `read`, `vm:example:role=tenant-vm` and `network:example:role=tenant`, a limited token did the following:
- It made a labelled network. `ifconfig` gave its description back exactly as written, including `:`, `@`, `/` and `+`.
- It made a labelled guest on that network with `PUT`, and a second `PUT` changed nothing. It then started the guest, stopped it and destroyed it.
- A destroy of the network was refused while the guest was on it. The network was destroyed once the guest was gone.

These were refused with `403`: a network without the label, `POST /api/vms`, a `PUT` that dropped the label, a guest on another platform's network or on the default network, a guest without the label, and the stop, relabel and destroy of an unlabelled guest. So were exec in a jail and destroying a network labelled otherwise. The anchor's rules for the host's other networks were the same afterwards.

### What it doesn't do

- **A leaked token can destroy its own guests and networks.** That comes with a worker that manages them. It can't reach a jail, a guest or a network labelled otherwise, an image, PF, or the default network.
- **No quota.** A leaked token can make guests until the host is full. The size of each one is the platform's to decide, and a quota is a later decision if one is asked for.
- **Snapshots of guests** aren't in the grant. A platform that needs them can ask, and they would follow JD-057's pattern.
