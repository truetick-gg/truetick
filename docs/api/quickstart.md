# TrueTick API Quickstart

Get started with the TrueTick Minecraft hosting API in minutes. This guide covers authentication, installation, and your first API calls across four platforms.

## Step 1: Create an API Key

1. Visit [truetick.gg/dashboard/api-keys](https://truetick.gg/dashboard/api-keys)
2. Click **Create New Key**
3. Give it a name (e.g., "dev", "integration")
4. Select the scopes you need:
   - `servers:read` — list and inspect servers
   - `servers:write` — create, start, stop, restart, delete, configure
   - `console` — run RCON commands
   - `files:read` — list and read files
   - `files:write` — write and delete files
   - `backups` — create, list, restore, delete backups
   - `billing:read` — view wallet and ledger
5. Click **Create** and copy the key (format: `ttk_…`). Save it securely — you won't see it again.

## Step 2: Make Your First Call

### SDK (npm)

Install the TypeScript SDK:

```bash
npm install @truetick/sdk
```

Use it in your code:

```typescript
import { TrueTickClient } from "@truetick/sdk";

const client = new TrueTickClient({
  apiKey: "ttk_your_key_here"
});

// Get account info
const whoami = await client.whoami();
console.log("Account ID:", whoami.accountId);

// List servers
const servers = await client.servers.list();
servers.forEach(s => console.log(`${s.hostname} (${s.state})`));

// Start a server
const server = await client.servers.start(servers[0].id);
console.log("Started:", server.hostname);

// Recent logs (snapshot)
const { lines } = await client.servers.recentLogs(servers[0].id, { tail: 100 });
lines.forEach(l => console.log(l));

// Follow logs live (break to stop)
for await (const line of client.servers.streamLogs(servers[0].id)) {
  console.log(line);
}
```

**Environment variable:** Omit `apiKey` to use `TRUETICK_API_KEY`:

```bash
export TRUETICK_API_KEY="ttk_your_key_here"
npx tsx script.ts
```

---

### CLI

Install globally:

```bash
npm install -g @truetick/cli
```

Log in and save your key:

```bash
truetick login --key ttk_your_key_here
# Saves to ~/.truetick/config.json
```

Run commands:

```bash
# Get account info
truetick whoami

# List servers
truetick servers list

# Start a server (pass the server ID from list)
truetick servers start <id>

# Get server details
truetick servers get <id>

# Run a console command
truetick console <id> "say Hello from CLI!"

# Recent logs (snapshot)
truetick logs <id> --tail 100

# Follow logs live (Ctrl-C to stop)
truetick logs <id> --follow

# View wallet
truetick wallet

# View as JSON
truetick servers list --json
```

**Environment variable:** Set `TRUETICK_API_KEY` to skip login:

```bash
export TRUETICK_API_KEY="ttk_your_key_here"
truetick servers list
```

---

### curl

Make raw HTTP requests to `https://api.truetick.gg` with the `x-api-key` header:

```bash
# Get account info
curl -H "x-api-key: ttk_your_key_here" \
  https://api.truetick.gg/v1/whoami

# Save account_id (from the whoami response)
ACCOUNT_ID="<from-whoami-response>"

# List servers
curl -H "x-api-key: ttk_your_key_here" \
  "https://api.truetick.gg/v1/servers?account_id=${ACCOUNT_ID}"

# Start a server
curl -X POST \
  -H "x-api-key: ttk_your_key_here" \
  -H "content-type: application/json" \
  "https://api.truetick.gg/v1/servers/<id>:start"

# Run a console command
curl -X POST \
  -H "x-api-key: ttk_your_key_here" \
  -H "content-type: application/json" \
  -d '{"command":"say Hello from curl!"}' \
  "https://api.truetick.gg/v1/servers/<id>:command"
```

---

### MCP (Claude Desktop)

Use the TrueTick MCP server to manage servers directly from Claude.

#### Install

1. Make sure you have an API key with the scopes you need.
2. Open Claude Desktop's config file:
   - **Windows:** `%APPDATA%\Claude\claude_desktop_config.json`
   - **Mac:** `~/Library/Application Support/Claude/claude_desktop_config.json`
   - **Linux:** `~/.config/Claude/claude_desktop_config.json`

3. Add the TrueTick server:

```json
{
  "mcpServers": {
    "truetick": {
      "command": "npx",
      "args": ["-y", "@truetick/mcp"],
      "env": {
        "TRUETICK_API_KEY": "ttk_your_key_here"
      }
    }
  }
}
```

4. Restart Claude Desktop to activate the server.

#### Use

Ask Claude:

> List my Minecraft servers

> Create a new 4GB server named "SMP"

> Get the TPS metrics for server abc123

> Restore a backup on my main server

> Add Chunky from Modrinth to my server

The MCP server exposes 30 tools covering the server-facing part of the API — not all 98 operations. Networks, capacity and regions have no tools; of the account operations only the wallet does, so the ledger, limits and checkout links stay REST-only. See [mcp/README.md](../../mcp/README.md) for the full tool catalog.

---

## Start from a Template

TrueTick provides pre-configured server templates (e.g., Paper Survival, creative-flat). Instead of creating a bare server, you can create directly from a template:

### SDK

```typescript
import { TrueTickClient } from "@truetick/sdk";

const client = new TrueTickClient({
  apiKey: "ttk_your_key_here"
});

// List available templates
const templates = await client.templates.list();
templates.forEach(t => console.log(`${t.id}: ${t.name}`));

// Create a server from a template
const server = await client.servers.createFromTemplate("paper-survival", "my-server");
console.log("Created:", server.hostname, "with type:", server.type);
```

### CLI

```bash
# List templates
truetick templates list

# Create server from template
truetick servers create --template paper-survival --name my-server
```

The server's hostname will be derived from `name`, and the server type (software) is inherited from the template.

---

## Next Steps

- **API reference** — see all endpoints, scopes, and error codes: [api-reference.md](api-reference.md)
- **SDK docs** — types, error handling, examples: [sdk/README.md](../../sdk/README.md)
- **CLI docs** — all commands and options: [cli/README.md](../../cli/README.md)
- **Deploy** — hosting the control-plane on your own infrastructure: [docs/ops/deploy.md](../ops/deploy.md)
