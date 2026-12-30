package main

import (
	"fmt"
	"io"
)

type (
	// helpFlag is one flag line in a command's help.
	helpFlag struct {
		name, value, description string
	}

	// helpCommand describes one command or subcommand for per-command help.
	helpCommand struct {
		name, summary string
		usage, details []string
		flags []helpFlag
		examples []string
		subs []helpCommand
		client bool
	}
)

// helpPathValue is the placeholder used for file and path flag arguments.
const helpPathValue = "PATH"

var (
	// globalHelpFlags is the flag section shown for commands that take the shared client flags.
	globalHelpFlags = []helpFlag{
		{
			name: "--profile",
			value: "NAME",
			description: "config profile for host, token and app domain",
		},
		{
			name: "--host",
			value: "URL",
			description: "supervisor URL (default WT_DEPLOY_HOST or the selected profile)",
		},
		{
			name: "--token",
			value: "TOKEN",
			description: "bearer token (default WT_TOKEN or the selected profile)",
		},
		{
			name: "--config",
			value: helpPathValue,
			description: "config file (default ~/.config/wt/config.json)",
		},
		{
			name: "--json",
			value: "",
			description: "print the raw API response",
		},
		{
			name: "--timeout",
			value: "DURATION",
			description: "request timeout (default 30s)",
		},
	}
	// helpCommands is the help registry in the order shown by wt help.
	helpCommands = []helpCommand{
		{
			name: "apps",
			summary: "list deployed apps",
			usage: []string{"wt apps [flags]"},
			details: []string{
				"Prints a table of apps with their host, status, readiness, PID and digest. --json returns the raw API response.",
			},
			examples: []string{"wt apps", "wt apps --json"},
			client: true,
		},
		{
			name: "logs",
			summary: "print or follow an app's logs",
			usage: []string{"wt logs <app> [flags]"},
			details: []string{
				"Without --follow the supervisor returns one page of entries. --follow consumes its SSE stream until interrupted.",
			},
			flags: []helpFlag{
				{
					name: "--tail",
					value: "N",
					description: "number of entries to fetch (default 200)",
				},
				{
					name: "--level",
					value: "LEVEL",
					description: "filter by level, for example warn",
				},
				{
					name: "--source",
					value: "app|supervisor",
					description: "filter by log source",
				},
				{
					name: "--q",
					value: "TEXT",
					description: "filter by a text query",
				},
				{
					name: "--follow",
					value: "",
					description: "stream entries as they arrive",
				},
			},
			examples: []string{"wt logs notes --tail 200 --level warn --source app", "wt logs notes --follow"},
			client: true,
		},
		{
			name: "jobs",
			summary: "inspect and manage durable jobs",
			usage: []string{"wt jobs <app> <action> [flags]"},
			client: true,
			subs: []helpCommand{
				{
					name: "list",
					summary: "list an app's jobs",
					usage: []string{"wt jobs <app> list [flags]"},
					flags: []helpFlag{
						{
							name: "--status",
							value: "STATUS",
							description: "pending, running, succeeded, failed, dead or canceled",
						},
					},
					examples: []string{"wt jobs ticker list --status dead"},
				},
				{
					name: "show",
					summary: "show one job",
					usage: []string{"wt jobs <app> show <id> [flags]"},
					examples: []string{"wt jobs ticker show <id>"},
				},
				{
					name: "enqueue",
					summary: "create a job",
					usage: []string{"wt jobs <app> enqueue [flags]"},
					flags: []helpFlag{
						{
							name: "--path",
							value: helpPathValue,
							description: "target path, for example /jobs/email (required)",
						},
						{
							name: "--method",
							value: "METHOD",
							description: "HTTP method (default POST)",
						},
						{
							name: "--body",
							value: "JSON",
							description: "request body",
						},
						{
							name: "--file",
							value: helpPathValue,
							description: "read the request body from a file",
						},
						{
							name: "--header",
							value: "KEY: VALUE",
							description: "request header; repeatable",
						},
						{
							name: "--run-at",
							value: "TIME",
							description: "RFC3339 time to run the job",
						},
						{
							name: "--max-attempts",
							value: "N",
							description: "maximum attempts (1-20)",
						},
						{
							name: "--idempotency-key",
							value: "KEY",
							description: "return the existing job for this key",
						},
					},
					examples: []string{`wt jobs ticker enqueue --path /jobs/beat --body '{"slot":1}' --max-attempts 5`},
				},
				{
					name: "cancel",
					summary: "cancel a pending job",
					usage: []string{"wt jobs <app> cancel <id> [flags]"},
					examples: []string{"wt jobs ticker cancel <id>"},
				},
				{
					name: "retry",
					summary: "retry a failed or dead job",
					usage: []string{"wt jobs <app> retry <id> [flags]"},
					examples: []string{"wt jobs ticker retry <id>"},
				},
			},
		},
		{
			name: "blobs",
			summary: "inspect and clean up an app's blobs",
			usage: []string{"wt blobs <app> <action> [flags]"},
			client: true,
			subs: []helpCommand{
				{
					name: "list",
					summary: "list stored blobs",
					usage: []string{"wt blobs <app> list [flags]"},
					examples: []string{"wt blobs blobbox list"},
				},
				{
					name: "delete",
					summary: "remove one blob by digest",
					usage: []string{"wt blobs <app> delete <digest> [flags]"},
					examples: []string{"wt blobs blobbox delete <digest>"},
				},
				{
					name: "gc",
					summary: "remove old blobs, or preview the removal",
					usage: []string{"wt blobs <app> gc [flags]"},
					details: []string{
						"The cutoff is explicit. Pass --keep for every digest the app still references, or run --dry-run first.",
					},
					flags: []helpFlag{
						{
							name: "--older-than",
							value: "DURATION",
							description: "minimum age, for example 720h (required)",
						},
						{
							name: "--keep",
							value: "DIGEST",
							description: "digest to protect; repeatable or comma-separated",
						},
						{
							name: "--dry-run",
							value: "",
							description: "report what would be removed",
						},
					},
					examples: []string{
						"wt blobs blobbox gc --older-than 720h --dry-run",
						"wt blobs blobbox gc --older-than 720h --keep <digest>,<digest>",
					},
				},
			},
		},
		{
			name: "db",
			summary: "run one-off SQL on an app's remote database",
			usage: []string{"wt db <app> <action> [flags]"},
			client: true,
			subs: []helpCommand{
				{
					name: "query",
					summary: "run a read-only SQL statement",
					usage: []string{"wt db <app> query <sql> [flags]", "wt db <app> query --sql <sql> [flags]"},
					details: []string{"Returns columns and rows from the app's SQLite database on the supervisor."},
					flags: []helpFlag{
						{
							name: "--sql",
							value: "SQL",
							description: "statement to run; can also follow the action as arguments",
						},
						{
							name: "--params",
							value: "JSON",
							description: "JSON array of bound parameters",
						},
						{
							name: "--max-rows",
							value: "N",
							description: "maximum rows to return",
						},
					},
					examples: []string{
						"wt db ire query 'select count(*) from user'",
						"wt db ire query --sql 'select * from membership where active = 0'",
					},
				},
				{
					name: "exec",
					summary: "run a write SQL statement",
					usage: []string{"wt db <app> exec <sql> [flags]", "wt db <app> exec --sql <sql> [flags]"},
					details: []string{
						"Runs one statement that changes the app's SQLite database on the supervisor. Use with care.",
					},
					flags: []helpFlag{
						{
							name: "--sql",
							value: "SQL",
							description: "statement to run; can also follow the action as arguments",
						},
						{
							name: "--params",
							value: "JSON",
							description: "JSON array of bound parameters",
						},
					},
					examples: []string{`wt db ire exec "update membership set active = 1 where user_id = 'usr_...'"`},
				},
			},
		},
		{
			name: "secrets",
			summary: "list, set and delete an app's secrets",
			usage: []string{"wt secrets <app> <action> [flags]"},
			details: []string{
				"Values are never printed. A change that the supervisor cannot apply live reports that a restart is required.",
			},
			client: true,
			subs: []helpCommand{
				{
					name: "list",
					summary: "print secret key names",
					usage: []string{"wt secrets <app> list [flags]"},
					examples: []string{"wt secrets passport list"},
				},
				{
					name: "set",
					summary: "write one secret from stdin or a file",
					usage: []string{"wt secrets <app> set <KEY> [flags]"},
					details: []string{
						"The value is read from stdin unless --file is given. One trailing newline is trimmed and the value is capped at 64 KiB.",
					},
					flags: []helpFlag{
						{
							name: "--file",
							value: helpPathValue,
							description: "read the value from a file instead of stdin",
						},
					},
					examples: []string{"printf 'client-secret' | wt secrets passport set OAUTH_CLIENT_SECRET"},
				},
				{
					name: "delete",
					summary: "remove one secret",
					usage: []string{"wt secrets <app> delete <KEY> [flags]"},
					examples: []string{"wt secrets passport delete OAUTH_CLIENT_SECRET"},
				},
			},
		},
		{
			name: "route",
			summary: "check that an app host is routed",
			usage: []string{"wt route check <app> [flags]"},
			flags: []helpFlag{
				{
					name: "--path",
					value: helpPathValue,
					description: "path to request (default /)",
				},
				{
					name: "--timeout",
					value: "DURATION",
					description: "probe timeout (default 8s)",
				},
			},
			examples: []string{"wt route check passport"},
			client: true,
		},
		{
			name: "doctor",
			summary: "report the supervisor runtime and optionally one app's route",
			usage: []string{"wt doctor [app] [flags]"},
			flags: []helpFlag{
				{
					name: "--path",
					value: helpPathValue,
					description: "path to request (default /)",
				},
				{
					name: "--timeout",
					value: "DURATION",
					description: "probe timeout (default 8s)",
				},
			},
			examples: []string{"wt doctor", "wt doctor passport"},
			client: true,
		},
		{
			name: "auth",
			summary: "save, switch and inspect supervisor credentials",
			usage: []string{"wt auth <login|status|logout|use> [flags]"},
			details: []string{
				"Credentials are stored in the shared config file with 0600 permissions. Use a scoped deploy token, not the admin bootstrap token. Profiles keep local and remote hosts, their tokens and app domains side by side.",
			},
			examples: []string{
				"wt auth login --profile remote --host https://wt.example.com --app-domain example.com",
				"wt auth login --profile local --host http://127.0.0.1:8080 --app-domain localhost",
				"wt auth use remote",
				"wt auth status --check",
				"wt auth logout",
			},
			subs: []helpCommand{
				{
					name: "login",
					summary: "save a supervisor URL and deploy token, optionally in a profile",
					usage: []string{"wt auth login [flags]"},
					details: []string{
						"The token is read from the terminal without echo or from stdin when piped. It is checked against GET /capabilities before the config is replaced. --profile creates or updates that profile; --app-domain maps <app>.localhost manifest hosts onto this target.",
					},
					flags: []helpFlag{
						{
							name: "--host",
							value: "URL",
							description: "supervisor URL (default WT_DEPLOY_HOST or the selected profile)",
						},
						{
							name: "--profile",
							value: "NAME",
							description: "config profile to create or update",
						},
						{
							name: "--app-domain",
							value: "DOMAIN",
							description: "app host suffix for <app>.localhost manifests",
						},
						{
							name: "--config",
							value: helpPathValue,
							description: "config file (default ~/.config/wt/config.json)",
						},
						{
							name: "--token-stdin",
							value: "",
							description: "read the token from stdin instead of the terminal",
						},
					},
					examples: []string{
						"wt auth login --profile remote --host https://wt.example.com --app-domain example.com",
						`printf '%s' "$WT_TOKEN" | wt auth login --profile local --host http://127.0.0.1:8080 --app-domain localhost --token-stdin`,
					},
				},
				{
					name: "status",
					summary: "show where the profile, host and token come from",
					usage: []string{"wt auth status [flags]"},
					details: []string{
						"Never prints the token. --check contacts the supervisor and reports whether it accepts the current credentials.",
					},
					flags: []helpFlag{
						{
							name: "--host",
							value: "URL",
							description: "supervisor URL override",
						},
						{
							name: "--profile",
							value: "NAME",
							description: "profile to inspect",
						},
						{
							name: "--config",
							value: helpPathValue,
							description: "config file (default ~/.config/wt/config.json)",
						},
						{
							name: "--check",
							value: "",
							description: "check the host and token against the supervisor",
						},
						{
							name: "--json",
							value: "",
							description: "print token-free status as JSON",
						},
					},
					examples: []string{"wt auth status", "wt auth status --profile local --check"},
				},
				{
					name: "logout",
					summary: "remove the saved token from a profile",
					usage: []string{"wt auth logout [flags]"},
					details: []string{
						"Leaves the supervisor URL, app domain and unrelated config fields in place. Without --profile, the active profile is used.",
					},
					flags: []helpFlag{
						{
							name: "--profile",
							value: "NAME",
							description: "profile to log out of",
						},
						{
							name: "--config",
							value: helpPathValue,
							description: "config file (default ~/.config/wt/config.json)",
						},
					},
					examples: []string{"wt auth logout", "wt auth logout --profile local"},
				},
				{
					name: "use",
					summary: "select the default profile",
					usage: []string{"wt auth use <profile>"},
					details: []string{"Sets the profile commands use when --profile or WT_PROFILE is not given."},
					examples: []string{"wt auth use local", "wt auth use remote"},
				},
			},
		},
		{
			name: "runtime",
			summary: "compare the local and supervisor wasmtime releases",
			usage: []string{"wt runtime [flags]"},
			flags: []helpFlag{
				{
					name: "--wasmtime",
					value: helpPathValue,
					description: "local wasmtime binary (default wasmtime)",
				},
			},
			examples: []string{"wt runtime"},
			client: true,
		},
		{
			name: "inspect",
			summary: "show an app's route, deployment, config, env and secrets",
			usage: []string{"wt inspect <app> [flags]"},
			details: []string{"With --dir, the local app.json is compared against the deployed configuration."},
			flags: []helpFlag{
				{
					name: "--dir",
					value: "DIR",
					description: "local app directory to compare (default .)",
				},
			},
			examples: []string{"wt inspect passport --dir ./passport"},
			client: true,
		},
		{
			name: "deploy",
			summary: "build and upload an app to the supervisor",
			usage: []string{"wt deploy [flags]"},
			details: []string{
				"Runs app.json's build commands, precompiles the component with wasmtime and uploads the bundle. The host is required and can come from --host, WT_DEPLOY_HOST or the selected profile. A profile's app_domain rewrites <app>.localhost manifest hosts for remote targets, and a local app host on a remote supervisor is refused before the build.",
			},
			flags: []helpFlag{
				{
					name: "--dir",
					value: "DIR",
					description: `app directory containing app.json (default ".")`,
				},
				{
					name: "--app",
					value: "NAME",
					description: "app name (default app.json name or directory name)",
				},
				{
					name: "--profile",
					value: "NAME",
					description: "config profile for host, token and app domain",
				},
				{
					name: "--host",
					value: "URL",
					description: "supervisor URL, for example http://127.0.0.1:8080",
				},
				{
					name: "--token",
					value: "TOKEN",
					description: "deploy bearer token",
				},
				{
					name: "--app-domain",
					value: "DOMAIN",
					description: "app host suffix for <app>.localhost manifest hosts",
				},
				{
					name: "--wasmtime",
					value: helpPathValue,
					description: "wasmtime binary (default wasmtime)",
				},
				{
					name: "--target",
					value: "TRIPLE",
					description: "wasmtime compile target (default supervisor target)",
				},
				{
					name: "--runtime",
					value: "BACKEND",
					description: "backend: wasm or native (default app.json or wasm)",
				},
				{
					name: "--app-host",
					value: "HOST",
					description: "override the app host in the uploaded app.json",
				},
				{
					name: "--config",
					value: helpPathValue,
					description: "config file (default ~/.config/wt/config.json)",
				},
				{
					name: "--json",
					value: "",
					description: "print only the raw API response",
				},
				{
					name: "--force-build",
					value: "",
					description: "rebuild the component and static phases",
				},
				{
					name: "--skip-build",
					value: "",
					description: "skip running app.json's build commands",
				},
				{
					name: "--skip-compile",
					value: "",
					description: "do not compile; include main.cwasm only if it exists",
				},
				{
					name: "--skip-route-check",
					value: "",
					description: "do not verify that the app host is already routed",
				},
				{
					name: "--env",
					value: "KEY=VALUE",
					description: "override one app.json env value (repeatable)",
				},
				{
					name: "--verify",
					value: "",
					description: "probe the public app host until the fresh deployment serves",
				},
				{
					name: "--verify-path",
					value: "PATH",
					description: "public path to probe for --verify (default /)",
				},
				{
					name: "--verify-timeout",
					value: "DURATION",
					description: "how long --verify waits (default 90s)",
				},
			},
			examples: []string{
				"wt deploy --dir ./notes --profile remote",
				"wt deploy --dir ./notes --app-host notes.example.com",
			},
		},
		{
			name: "rollback",
			summary: "restore a previous deployment, optionally with a snapshot",
			usage: []string{"wt rollback <app> <deployment-id> [flags]"},
			flags: []helpFlag{
				{
					name: "--backup",
					value: "SNAPSHOT",
					description: "also restore this snapshot, swapping code and data together",
				},
			},
			examples: []string{
				"wt rollback notes 20261101T120000.000000000Z",
				"wt rollback notes 20261101T120000.000000000Z --backup storage-20261101T120000.000000000Z.db",
			},
			client: true,
		},
		{
			name: "backup",
			summary: "list, create, restore, download and import snapshots",
			usage: []string{"wt backup <action> <app> [flags]"},
			client: true,
			subs: []helpCommand{
				{
					name: "list",
					summary: "list retained snapshots and mark the current one",
					usage: []string{"wt backup list <app> [flags]"},
					examples: []string{"wt backup list notes"},
				},
				{
					name: "create",
					summary: "take a snapshot now",
					usage: []string{"wt backup create <app> [flags]"},
					examples: []string{"wt backup create notes"},
				},
				{
					name: "restore",
					summary: "replace the app's data with a snapshot",
					usage: []string{"wt backup restore <app> <snapshot> [flags]"},
					examples: []string{"wt backup restore notes storage-20261101T120000.000000000Z.db"},
				},
				{
					name: "download",
					summary: "download a snapshot archive",
					usage: []string{"wt backup download <app> <snapshot> [flags]"},
					flags: []helpFlag{
						{
							name: "--out",
							value: "FILE",
							description: "output path (default <snapshot>.tar.gz)",
						},
					},
					examples: []string{"wt backup download notes storage-20261101T120000.000000000Z.db --out notes.tar.gz"},
				},
				{
					name: "import",
					summary: "store an exported snapshot archive without restoring it",
					usage: []string{"wt backup import <app> <archive.tar.gz> [flags]"},
					examples: []string{"wt backup import notes notes.tar.gz"},
				},
			},
		},
		{
			name: "config",
			summary: "show or patch an app's runtime config",
			usage: []string{"wt config <action> <app> [flags]"},
			client: true,
			subs: []helpCommand{
				{
					name: "show",
					summary: "print the effective config and its ETag",
					usage: []string{"wt config show <app> [flags]"},
					examples: []string{"wt config show notes"},
				},
				{
					name: "set",
					summary: "apply a JSON merge patch with optional If-Match",
					usage: []string{"wt config set <app> [flags]"},
					flags: []helpFlag{
						{
							name: "--data",
							value: "JSON",
							description: "inline JSON patch",
						},
						{
							name: "--file",
							value: helpPathValue,
							description: "read the JSON patch from a file",
						},
						{
							name: "--if-match",
							value: "ETAG",
							description: "only apply when the ETag still matches",
						},
					},
					examples: []string{`wt config set notes --data '{"memory_mb":256}' --if-match '"etag"'`},
				},
			},
		},
		{
			name: "open",
			summary: "open an app in the browser",
			usage: []string{"wt open <app> [flags]"},
			flags: []helpFlag{
				{
					name: "--print",
					value: "",
					description: "print the URL instead of opening it",
				},
			},
			examples: []string{"wt open notes"},
			client: true,
		},
		{
			name: "build",
			summary: "build an upload bundle locally, without a supervisor",
			usage: []string{"wt build [flags]", "wt bundle [flags]"},
			details: []string{
				"Runs the component and static phases, precompiles the component when wasmtime is available and writes the tarball. This is the local build path for the pinned Containerfile.",
			},
			flags: []helpFlag{
				{
					name: "--dir",
					value: "DIR",
					description: `app directory containing app.json (default ".")`,
				},
				{
					name: "--profile",
					value: "NAME",
					description: "config profile for the app domain",
				},
				{
					name: "--app-domain",
					value: "DOMAIN",
					description: "app host suffix for <app>.localhost manifest hosts",
				},
				{
					name: "--config",
					value: helpPathValue,
					description: "config file (default ~/.config/wt/config.json)",
				},
				{
					name: "--wasmtime",
					value: helpPathValue,
					description: "wasmtime binary (default wasmtime)",
				},
				{
					name: "--target",
					value: "TRIPLE",
					description: "wasmtime compile target (default x86_64-unknown-linux-musl)",
				},
				{
					name: "--runtime",
					value: "BACKEND",
					description: "backend: wasm or native (default app.json or wasm)",
				},
				{
					name: "--app-host",
					value: "HOST",
					description: "override the app host in the uploaded app.json",
				},
				{
					name: "--out",
					value: "FILE",
					description: "output file (default <name>.tar.gz)",
				},
				{
					name: "--force-build",
					value: "",
					description: "rebuild the component and static phases",
				},
				{
					name: "--skip-build",
					value: "",
					description: "skip running app.json's build commands",
				},
				{
					name: "--skip-compile",
					value: "",
					description: "do not compile; include main.cwasm only if it exists",
				},
			},
			examples: []string{"wt build --dir ./notes --out notes.tar.gz"},
		},
		{
			name: "dev",
			summary: "run an app locally with the dev supervisor",
			usage: []string{"wt dev [flags]"},
			details: []string{
				"Builds and deploys into a local supervisor, serves the app at <app>.localhost and runs the SvelteKit dev server when a web directory exists.",
			},
			flags: []helpFlag{
				{
					name: "--dir",
					value: "DIR",
					description: `app directory containing app.json (default ".")`,
				},
				{
					name: "--workspace",
					value: "DIR",
					description: "serve every child app together",
				},
				{
					name: "--port",
					value: "N",
					description: "loopback port for the dev supervisor (default 8080)",
				},
				{
					name: "--admin-port",
					value: "N",
					description: "separate admin port (default app port + 1)",
				},
				{
					name: "--wasmtime",
					value: helpPathValue,
					description: "wasmtime binary (default wasmtime)",
				},
				{
					name: "--target",
					value: "TRIPLE",
					description: "wasmtime compile target (default match the local wasmtime)",
				},
				{
					name: "--supervisor",
					value: helpPathValue,
					description: "supervisor binary (default PATH, then build from ../../supervisor)",
				},
				{
					name: "--app-host",
					value: "HOST",
					description: "override the app host (default <app>.localhost)",
				},
				{
					name: "--runtime",
					value: "BACKEND",
					description: "backend: wasm or native (default app.json or wasm)",
				},
				{
					name: "--skip-build",
					value: "",
					description: "skip running app.json's build commands",
				},
				{
					name: "--skip-compile",
					value: "",
					description: "reuse an existing main.cwasm",
				},
				{
					name: "--watch",
					value: "BOOL",
					description: "rebuild and redeploy when inputs change (default true)",
				},
				{
					name: "--vite",
					value: "BOOL",
					description: "run the SvelteKit dev server with HMR when web exists (default true)",
				},
			},
			examples: []string{"wt dev --dir ./notes", "wt dev --workspace ./example"},
		},
		{
			name: "new",
			summary: "scaffold a new app",
			usage: []string{"wt new [flags]"},
			flags: []helpFlag{
				{
					name: "--dir",
					value: helpPathValue,
					description: `directory to scaffold the app in (default ".")`,
				},
				{
					name: "--module",
					value: helpPathValue,
					description: "Go module path for a standalone app (default app name)",
				},
				{
					name: "--sdk",
					value: helpPathValue,
					description: "replace the published Go SDK with a local wt/packages checkout",
				},
				{
					name: "--contract",
					value: "valibot|none",
					description: "contract pipeline (default valibot)",
				},
			},
			examples: []string{"wt new --dir ./notes", "wt new --dir ./notes --sdk ../wt/packages --contract none"},
		},
		{
			name: "contract",
			summary: "generate or check an app's JSON Schema and Go contract",
			usage: []string{"wt contract [flags]"},
			flags: []helpFlag{
				{
					name: "--dir",
					value: "DIR",
					description: `app directory containing app.json (default ".")`,
				},
				{
					name: "--check",
					value: "",
					description: "verify the generated files without writing them",
				},
				{
					name: "--compat",
					value: "",
					description: "report breaking schema changes against the contract source at a git ref without writing them",
				},
				{
					name: "--compat-ref",
					value: "REF",
					description: "git ref the compat check compares against (default HEAD)",
				},
			},
			examples: []string{
				"wt contract --dir ./passport",
				"wt contract --dir ./passport --check",
				"wt contract --dir ./passport --compat --compat-ref main",
			},
		},
		{
			name: "completion",
			summary: "print a shell completion script",
			usage: []string{"wt completion <bash|zsh|fish>"},
			examples: []string{"wt completion bash", "wt completion zsh", "wt completion fish"},
		},
		{
			name: "help",
			summary: "show this help or one command's help",
			usage: []string{"wt help [command] [subcommand]"},
			details: []string{"Every command also accepts -h or --help, for example wt jobs enqueue --help."},
			examples: []string{"wt help", "wt help logs", "wt help jobs enqueue"},
		},
	}
)

// findHelpCommand returns the top-level help entry, following the build alias.
func findHelpCommand(name string) *helpCommand {
	if name == "bundle" {
		name = "build"
	}

	for index := range helpCommands {
		if helpCommands[index].name == name {
			return &helpCommands[index]
		}
	}

	return nil
}

// findHelpSub returns the named subcommand of cmd.
func findHelpSub(cmd *helpCommand, name string) *helpCommand {
	for index := range cmd.subs {
		if cmd.subs[index].name == name {
			return &cmd.subs[index]
		}
	}

	return nil
}

// helpTarget turns command arguments into a help lookup path. If a help flag is present, the tokens before it are searched for a subcommand so wt jobs enqueue --help shows enqueue's help.
func helpTarget(command string, args []string) []string {
	target := []string{command}
	topic := findHelpCommand(command)

	if topic == nil || len(topic.subs) == 0 {
		return target
	}

	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			break
		}

		if sub := findHelpSub(topic, arg); sub != nil {
			return append(target, sub.name)
		}
	}

	return target
}

// printCommandIndex lists every top-level command and points at per-command help.
func printCommandIndex(w io.Writer) {
	fmt.Fprintln(w, "usage: wt <command> [flags]")
	fmt.Fprintln(w, "       wt                        show the local app, host and config path")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "commands:")

	var width int

	for _, command := range helpCommands {
		width = max(width, len(command.name))
	}

	for _, command := range helpCommands {
		fmt.Fprintf(w, "  %-*s  %s\n", width, command.name, command.summary)
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, "run `wt help <command>` for that command's flags and examples; -h and --help work too")
}

// printHelpFlags aligns flag names and their descriptions.
func printHelpFlags(w io.Writer, flags []helpFlag) {
	labels := make([]string, len(flags))

	var width int

	for index, flag := range flags {
		label := flag.name

		if flag.value != "" {
			label += " " + flag.value
		}

		labels[index] = label
		width = max(width, len(label))
	}

	for index, flag := range flags {
		fmt.Fprintf(w, "  %-*s  %s\n", width, labels[index], flag.description)
	}
}

// printCommandHelp prints one command or subcommand.
func printCommandHelp(w io.Writer, command *helpCommand, title string, client bool) {
	fmt.Fprintf(w, "wt %s - %s\n\n", title, command.summary)
	fmt.Fprintln(w, "usage:")

	for _, line := range command.usage {
		fmt.Fprintf(w, "  %s\n", line)
	}

	if len(command.details) > 0 {
		fmt.Fprintln(w)

		for _, line := range command.details {
			fmt.Fprintln(w, line)
		}
	}

	if len(command.flags) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "flags:")
		printHelpFlags(w, command.flags)
	}

	if client {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "global flags (accepted anywhere):")
		printHelpFlags(w, globalHelpFlags)
	}

	if len(command.subs) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "subcommands:")

		var width int

		for _, sub := range command.subs {
			width = max(width, len(sub.name))
		}

		for _, sub := range command.subs {
			fmt.Fprintf(w, "  %-*s  %s\n", width, sub.name, sub.summary)
		}

		fmt.Fprintf(w, "\nrun `wt help %s <subcommand>` for details\n", command.name)
	}

	if len(command.examples) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "examples:")

		for _, example := range command.examples {
			fmt.Fprintf(w, "  %s\n", example)
		}
	}
}

// writeHelp prints the command index, or one command or subcommand's help.
func writeHelp(w io.Writer, args []string) error {
	if len(args) == 0 {
		printCommandIndex(w)
		return nil
	}

	topic := findHelpCommand(args[0])
	if topic == nil {
		return fmt.Errorf("unknown command %q", args[0])
	}

	inheritClient := topic.client
	title := topic.name

	if len(args) > 1 {
		sub := findHelpSub(topic, args[1])
		if sub == nil {
			return fmt.Errorf("unknown subcommand %q for %s", args[1], topic.name)
		}

		topic = sub
		title += " " + sub.name
	}

	printCommandHelp(w, topic, title, inheritClient)

	return nil
}
