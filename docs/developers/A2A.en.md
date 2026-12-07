# A2A client protocol

[简体中文](A2A.md)

NekoCode serves A2A 1.0 over HTTP+JSON. Discover the public `GET /.well-known/agent-card.json` and read the URL in `supportedInterfaces`. These examples assume the advertised prefix is `/a2a`. Inbound requests support text and interaction replies. Files, push notifications, JSON-RPC and gRPC are unavailable on the server. [Deployment and outbound use](../users/integrations/A2A_GUIDE.en.md)

## Send a text task

```sh
curl http://127.0.0.1:8765/a2a/message:send \
  -H "Authorization: Bearer $NEKOCODE_DAEMON_TOKEN" \
  -H 'A2A-Version: 1.0' -H 'Content-Type: application/a2a+json' \
  -d '{"message":{"messageId":"m1","role":"ROLE_USER","parts":[{"text":"Describe this project"}]}}'
```

`POST /a2a/message:send` waits for completion or input by default. Set top-level `configuration.returnImmediately=true` to return early. List tasks with `GET /a2a/tasks`, read status with `GET /a2a/tasks/{id}` and cancel with `POST /a2a/tasks/{id}:cancel`. Authenticate POSTs through headers. Each runtime runs one foreground task and A2A does not run Super Agent.

Use a new `messageId` per message. Omit `contextId` and `taskId` for a new conversation, reuse only `contextId` for another turn, and supply both to answer an interaction. Contexts share the daemon workspace and permissions. Task IDs and native run IDs are independent. Eviction or restart can discard mappings.

## Handle approvals and questions

On `TASK_STATE_INPUT_REQUIRED`, display `status.message.parts`. Reply with an `allowed` boolean for approvals or ordered `answers` or `rejected` for questions. Include the original `interactionId` in the Data Part or message `metadata`. Missing, stale or conflicting IDs leave the original request pending.

```json
{"message":{"messageId":"m2","taskId":"task-id","contextId":"context-id","role":"ROLE_USER","parts":[{"data":{"interactionId":"approval-id","allowed":true}}]}}
```

## Streaming and limits

`POST /a2a/message:stream` sends a task and opens SSE. Replace an artifact when `append=false` and append when true. `POST /a2a/tasks/{id}:subscribe` delivers complete snapshots that replace local state. A connection can end while waiting for input. Resubscribe after replying. Check SSE `error` events, terminal state and `system` warnings. Use the confirmed `result` as final output.

The body limit is 8 MiB, total text and each Data Part are limited to 1 MiB, and each task, context or message ID to 256 bytes. Inspect side effects after failure or cancellation. The adapter rejects `/new`, `/fork` and parameterized `/sessions`. Start another conversation with a new Context. [Retention and cleanup](../maintainers/A2A.en.md)
