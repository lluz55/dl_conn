---
type: task
title: "S18 — Passkey depois do login Nostr"
description: "Segundo fator WebAuthn no daemon, para que uma chave Nostr copiada não baste para entrar."
timestamp: 2026-12-24T00:00:00Z
---

# S18 — Passkey depois do login Nostr

Decisões em [security.md](../concepts/security.md#passkey-depois-do-login-nostr-authpasskey).

- [x] Token e sessão ligados ao npub; prazo máximo de sessão.
- [x] Níveis de acesso por serviço (`internal/auth/access.go`).
- [x] Cerimônias, armazenamento e recuperação (`internal/passkey`).
- [x] Página no túnel, também dentro do iframe do launcher.
- [x] CLI `dl_conn passkey enroll|list|revoke|recovery`.
- [ ] Testar com autenticadores reais (celular e computador, aba e iframe).
- [ ] Ligar no n100: cadastrar antes, depois `auth.passkey.required: true`.
