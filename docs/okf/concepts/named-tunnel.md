---
type: architecture-decision
---

# Túnel nomeado: hostname fixo na Cloudflare (`tunnel.mode: named`)

O modo padrão (`quick`) pede à Cloudflare um hostname `*.trycloudflare.com`
efêmero: muda a cada restart do `cloudflared`, leva minutos para propagar no
DNS e não tem SLA. O modo `named` roda um **Cloudflare Tunnel gerenciado
remotamente** numa zona própria, com hostname fixo (ex.: `dl.example.com`).

## O que muda — e o que não muda

- **Sem rotação:** o daemon publica `tunnel.publicURL` assim que o conector
  sobe; um restart republica a mesma URL, e o consumidor já trata URL igual
  como "não rotacionou" (`cmd/dl_conn/main.go`). Nada de esperar propagação de
  DNS: o registro já existe.
- **Sinalização intacta:** a URL continua anunciada por DM NIP-44; o SPA não
  sabe (nem precisa saber) qual modo está em uso. Nenhum campo de protocolo
  mudou.
- **Auth intacta:** a superfície pública é a mesma (sessão Zero-Trust,
  `/auth`, CSP, cookies). Um hostname fixo é descobrível e escaneável — o
  aleatório do quick tunnel nunca foi controle de acesso, mas era uma camada
  de obscuridade que deixa de existir. Opcionalmente, WAF/rate limiting da
  Cloudflare podem ficar na frente.
- **Cache da borda:** numa zona própria a Cloudflare cacheia por extensão
  (`.jpg`, `.js`, `.css`…) e ignora cookies na chave — medido: `cf-cache-status:
  HIT` em `/style.css`. Sem defesa, um snapshot autenticado ficaria servível a
  qualquer um pela mesma URL, sem a requisição chegar ao daemon. Por isso todo
  response proxied sai com `Cache-Control: private` e sem
  `CDN-Cache-Control`/`Cloudflare-CDN-Cache-Control`/`Surrogate-Control`
  (`internal/proxy/cache.go`).
- **Confiança na conta:** quem controla a conta (ou um API token com Tunnel/DNS
  Edit) pode reapontar o hostname ou pôr um Worker na frente e ler o tráfego;
  quem tem o token do conector pode registrar um conector e receber parte das
  requisições. Conta com 2FA, API token revogado após o provisionamento,
  token do conector só no SOPS (rotacionável pela API).
- **Subdomínios irmãos são o mesmo *site*:** com `trycloudflare.com` (na PSL)
  cada túnel era um site; numa zona própria, `outro.example.com` é *same-site*
  com `dl.example.com`, então `SameSite=Lax` não barra requisições vindas dele
  e ele pode semear cookies com `Domain=example.com`. Só hospede na mesma zona
  o que for confiável. Requisições `same-site` que não sejam navegação GET já
  não autenticam com o cookie de sessão (item 10 de
  [security.md](security.md#hardening-de-borda)); pendente: prefixo `__Host-`
  no cookie de sessão contra *cookie tossing*.
- **Recursos da zona:** Rocket Loader, Email Obfuscation e Auto Minify
  reescrevem HTML; mantenha-os desligados para o hostname.
- **Embutir no launcher:** com o SPA servido de um subdomínio da **mesma
  zona** (ex.: Pages com domínio próprio em `app.example.com`), launcher e
  serviços ficam no mesmo *site* — o iframe deixa de ser cross-site, cookies
  `SameSite=Lax` funcionam e Safari/iOS deixam de depender de CHIPS. Ver
  [security.md](security.md#serviços-embutidos-no-launcher-authembedorigin).

## Configuração

```yaml
tunnel:
  mode: named
  publicURL: "https://dl.example.com"   # origem https, sem path
  tokenFile: "/run/secrets/..."         # ou --tunnel-token-file
```

- O token do conector é segredo (quem o tem pode servir o hostname): fica em
  SOPS, nunca no git. O daemon só confere que o arquivo existe e é legível; o
  conteúdo é lido pelo `cloudflared` (`tunnel run --token-file`) e nunca
  entra no processo nem no log.
- NixOS: `services.dl-conn.tunnelTokenFile` carrega o arquivo via
  `LoadCredential` (o `DynamicUser` não lê um segredo root-owned) e passa
  `--tunnel-token-file %d/cloudflare-tunnel-token`.
- O ingress (`publicURL` → `http://127.0.0.1:<listenPort>`, resto → 404) mora
  na conta Cloudflare, não no daemon.

## Provisionamento pela API

Token de API com escopo mínimo: **Account › Cloudflare Tunnel › Edit**,
**Zone › DNS › Edit** e **Zone › Zone › Read**, restrito à zona usada.
Passos (idempotentes):

1. `GET /zones?name=<zona>` → `zone_id`, `account_id`.
2. `GET /accounts/{acc}/cfd_tunnel?name=<nome>`; se não existe,
   `POST /accounts/{acc}/cfd_tunnel` com `config_src: "cloudflare"`.
3. `PUT /accounts/{acc}/cfd_tunnel/{id}/configurations` com o ingress.
4. `POST /zones/{zone}/dns_records`: `CNAME <host> → <id>.cfargotunnel.com`,
   `proxied: true` (nunca sobrescrever um registro existente diferente).
5. `GET /accounts/{acc}/cfd_tunnel/{id}/token` → arquivo `0600` → SOPS.

## Frente externa: Tailscale Funnel (`tunnel.mode: external`)

Com a Cloudflare (quick ou named) o TLS termina na borda dela, que lê todo o
tráfego em claro — cookies, tokens, câmeras. O modo `external` não roda
`cloudflared`: outra frente publica `publicURL` e encaminha para
`listenPort`, e o daemon só anuncia a URL (Nostr, readiness, diagnóstico
seguem iguais).

Com o **Tailscale Funnel** (`tailscale funnel --bg --https=443
http://127.0.0.1:9099`) o TLS termina no próprio host, no `tailscaled`; o
relay do Funnel só repassa bytes cifrados ("cannot decrypt", docs da
Tailscale). Trocas aceitas:

- **Hostname** só `*.ts.net` (sem domínio próprio). O PSL lista `ts.net`
  (e `*.c.ts.net`), **não** `*.ts.net`: o *site* é o tailnet inteiro
  (`tailXXXX.ts.net`), não o nó. Todo outro nó do mesmo tailnet que sirva algo
  (`tailscale serve`/Funnel) é *same-site* com o `dl_conn` — `SameSite=Lax`
  não o barra e ele pode semear cookies com `Domain=tailXXXX.ts.net`. O nó
  próprio isola só a *origem* (CORS, `localStorage`, cookies host-only); o
  daemon barra o resto no servidor (item 10 de
  [security.md](security.md#hardening-de-borda)).
- **IP do cliente:** medido em 2026-12-11, toda requisição pelo Funnel chega
  como `127.0.0.1`. Por isso o rate limit de `/auth` cobra só falhas (item 5
  de [security.md](security.md#hardening-de-borda)) e o vínculo sessão-IP não
  distingue clientes neste modo.
- **Funnel é beta** e tem limite de banda não configurável; WebSocket não é
  documentado — medir com as câmeras antes de depender disso.
- **Sem borda protetora** (WAF, rate limit da Cloudflare): só o dl_conn.
- **Metadados**: o relay vê IP, horário e volume; a Tailscale controla o DNS
  de `ts.net` (um certificado emitido por ela apareceria nos logs de CT).
- **`Cf-Connecting-Ip` deixa de ser confiável**: sem a Cloudflare na frente,
  nada remove o header, e o cliente escolheria o próprio endereço (burlando
  o rate limit de `/auth` e o vínculo sessão-IP). Em `external` o daemon o
  ignora (`auth.TrustCloudflareClientIP(false)`); o endereço vem só da
  conexão. Se o Funnel não repassar o IP real numa conexão HTTP, todos os
  clientes aparecem como `127.0.0.1` — medir; a alternativa é o Funnel TCP
  com PROXY protocol e o TLS terminando no dl_conn.

No n100: `services.tailscale` com `--netfilter-mode=off` (o ruleset nftables
do roteador é a única fonte de regras; `tailscale0` sem accept no input) e
`--accept-dns=false` (o n100 é o resolvedor da rede).

## Onde está no código

- `internal/config/config.go` — `TunnelConfig.Mode/PublicURL/TokenFile`,
  `validate`, `RequireTokenFile`.
- `internal/tunnel/manager.go` — `WithNamedTunnel`, `WithExternalURL`, `args`, `adoptURL`.
- `cmd/dl_conn/main.go` — `--tunnel-token-file`.
- `nixos/module.nix` — `tunnelTokenFile`.
- `internal/proxy/cache.go` — `forcePrivateCaching`.
- `internal/auth/clientip.go` — `TrustCloudflareClientIP`.
