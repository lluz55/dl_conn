---
type: security
---

# Segurança: chaves, cifra e modelo de confiança

## Gestão de chaves (a decisão mais crítica)

A chave privada Nostr **é** a identidade **e** a chave de cifra. Vazou =
comprometeu tudo.

| Plataforma | Estratégia |
|------------|------------|
| Web (SPA `web/`) | A chave **nunca** é gravada em `localStorage`/`sessionStorage` em texto claro: vive em memória e o único formato em repouso é o cofre **AES-256-GCM** de `web/js/crypto_vault.js`. Opções de login: NIP-07 (extensão do navegador) ou NIP-46 (assinador remoto/bunker). |
| Daemon Go (`dl_conn`) | A nsec é injetada em runtime via `--nsec` / `--nsec-file` / `nostr.nsec` / `nostr.nsecFile` (SOPS) — **nunca** hardcoded nem versionada. |

A chave do daemon deriva de segredo injetado (SOPS/`nsecFile`), nunca em texto
plano no disco. NIP-46 é recomendado também em desktop/servidor.

## Cofre do SPA: PIN e biometria (PRF)

Vale só para o **login antigo** (LEGACY-NPUB). Um aparelho pareado não tem
nsec: ver [Aparelhos pareados](#aparelhos-pareados-dl-link-v1).

O cofre local em `web/js/crypto_vault.js` cifra a chave privada com
AES-256-GCM. A biometria adiciona um sidecar ao cofre por PIN:

- **Vault PIN (primário e recuperação):** a chave AES é derivada do PIN
  digitado via PBKDF2-SHA256 (300k iterações). O envelope tem `salt` +
  `iv` + `ciphertext` + `authTag`. Ele não é substituído ao ativar a
  biometria, portanto continua sendo o caminho de recuperação se a
  credencial WebAuthn for apagada ou redefinida.
- **Sidecar PRF (preferido em mobile):** `enableBiometric` registra uma
  credencial WebAuthn com a extensão **PRF** e deriva a chave AES do
  sidecar via HKDF-SHA256 a partir do *output* PRF
  (`info = "dl_conn/vault-key/v1"`, `salt = vaultSalt` aleatório).
  O envelope ganha `mode: "prf"`, `prfSalt` (32 B persistidos) e
  `vaultSalt` (16 B). A chave AES é `extractable: false`: o *output*
  PRF entra em `crypto.subtle` como IKM do HKDF e nunca vira bytes
  exportáveis.

  O PRF output é **determinístico** para a mesma (credencial, prfSalt);
  a única entidade capaz de produzi-lo é o autenticador de plataforma.
  Por isso o sidecar sobrevive a um reload de aba sem pedir o PIN. Em
  navegadores/autenticadores sem PRF, `enableBiometric` cai para o
  bridge `_bioPin` legado e o usuário precisa redigitar o PIN após um
  reload (ver `web/js/session_manager.js#unlockWithBiometric`).

  O salt PRF **não** é segredo: é um índice que diz ao autenticador
  *qual* derivação produzir. O segredo é o output, que vive no
  hardware. Persistir o `prfSalt` no `localStorage` ao lado do
  envelope é equivalente, em modelo de ameaça, a anotar o nome de um
  arquivo que o cofre de chaves do sistema guarda.

`webauthn_manager.js#registerCredential`/`#authenticateBiometric`
omitir o campo `rp.id` quando o `location.hostname` é um IP (WebAuthn
rejeita IPs nessa posição); o navegador usa então o domínio efetivo
da origem, o que funciona para os subdomínios `trycloudflare.com` e
para `localhost`, e é a configuração aceita pelo Chrome do Android.

## Cifra e integridade

- Todo payload de sinalização: NIP-44 v2 (ChaCha20 + Poly1305), auto-cifra.
- Assinatura Schnorr (secp256k1) verificada em todo evento recebido.
- O cofre do SPA e o canal NIP-44 protegem a chave/segredo em trânsito e em
  repouso no cliente; o daemon não persiste a nsec.

## Modelo de confiança

Relays não são confiáveis: não veem conteúdo (cifrado), não podem forjar
eventos (assinatura), no máximo omitem/atrasam. Mitigar com múltiplos
relays; preferir relays autenticados (NIP-42) para reduzir exposição de
metadados.

A cobertura de NIP-42 é **simétrica cliente↔daemon** desde S17: o cliente
responde via `relay._onauth` (commit `ae7e3e2`), o daemon responde via
`nostr.WithAuthHandler(c.signAuthEvent)` no `SimplePool`. Sem o lado do
daemon, relays que endureceram para `auth-required:` (ex.: `damus.io`,
`nostr.land`) fecham o subscribe na hora e o daemon fica surdo aos pedidos
de descoberta — sintoma idêntico ao "relay sumiu" do log de 2026-09-10,
mas com causa diferente (NIP-42, não SocketIdle).

## Allowlist de npubs do daemon (`dl_conn`)

Quem pode falar com o host é decidido por `nostr.authorizedNpubs`
(`config.yaml`). `NewClient` decodifica cada npub para hex e monta
`Client.authorized`, sempre incluindo a própria pubkey do host
(`internal/nostr/client.go`). DM de remetente fora da lista é **descartado em
silêncio** por `ParseEvent` — sem resposta e sem erro vazado, para não
confirmar a existência do host a quem sonda. O lado do cliente só percebe isso
como timeout (a SPA avisa após 30 s, ver [[10-nsec-session-start]]).

Regras que decorrem disso:

- A lista é **allowlist, nunca denylist**: um npub desconhecido não tem
  caminho de fallback.
- Assinatura Schnorr é verificada antes da checagem de autorização — o campo
  `PubKey` do evento sozinho não prova nada.
- Eventos com mais de 5 min (`maxEventAge`) são rejeitados: sem isso um relay
  poderia **repetir** um DM antigo de um remetente legítimo.
- Alterar a lista com o daemon rodando é a [[11-runtime-npub-authorization]] —
  a leitura de `Client.authorized` acontece na goroutine do `Serve`, então
  qualquer recarga precisa de lock, e a pubkey do host tem de sobreviver a ela.

## Onde isso vive no código

- Web: `web/js/crypto_vault.js` (cofre AES-256-GCM, modo PIN e modo PRF),
  `web/js/webauthn_manager.js` (WebAuthn com extensão PRF),
  `web/js/session_manager.js` (decisão PIN vs. PRF em `enableBiometric` /
  `unlockWithBiometric`),
  `web/js/nostr_auth.js` / `web/js/nostr_client.js` (login NIP-07/46),
  `web/index.html` (CSP `script-src 'self'`; bibliotecas vendored em
  `web/vendor/`).
- Daemon Go: `internal/nostr/client.go` (allowlist, verificação de assinatura,
  janela anti-replay) e `internal/config/config.go` (`authorizedNpubs`,
  `GetNsec`).

## Proxy dinâmico de portas locais

A rota `/local/<porta>/` reutiliza a sessão Zero-Trust vinculada ao IP, mas
nunca aceita um host fornecido pelo cliente: o destino é construído pelo daemon
como `http://127.0.0.1:<porta>`. Portas privilegiadas (`<1024`), a porta HTTP
do próprio daemon, sua porta adjacente de diagnóstico e a denylist adicional
`dynamicPorts.deniedPorts` são bloqueadas. Upgrade de WebSocket não é suportado.
Antes de encaminhar, o proxy remove o cookie de sessão do `dl_conn`, o cookie
de contexto de serviço e credenciais `dsh-auth-*`/`dl_conn_launch_*`, evitando
entregá-los ao processo arbitrário escolhido pela porta. O recurso é habilitado
por padrão para usuários já autorizados; operadores devem acrescentar à
denylist qualquer porta sensível específica do host.

## Bootstrap de sessão de serviços internos

Serviços com uma segunda autenticação de lançamento — um processo que imprime
uma URL de acesso própria, com token, em vez de confiar na sessão do proxy —
podem configurar `launchTokenFile`. O arquivo contém a URL local impressa pelo
processo. Somente depois de validar a sessão Zero-Trust do `dl_conn`, o proxy
confere que a URL pertence exatamente ao `target`, resgata o token via loopback
e devolve apenas o cookie assinado com `Path=/`, necessário para APIs absolutas
na raiz (`/api/...`), e reforçado com `Secure`, `HttpOnly` e
`SameSite=Lax`. O proxy remove cookies `dsh-auth-*` antes de encaminhar a outros
serviços; somente o serviço configurado recebe o cookie de sua autoridade.
Um marcador `HttpOnly` restrito ao prefixo identifica que o cookie raiz já foi
emitido pelo proxy; assim, cookies legados restritos ao prefixo do serviço
(`/dsh/` no caso que originou o recurso) não impedem a
migração automática no próximo acesso. Isso reduz exposição entre backends,
mas não isola aplicações que compartilham
a mesma origem no navegador. `Lax` permite a navegação GET
iniciada no frontend de outro domínio; `Strict` suprime o cookie nessa cadeia
de redirecionamentos e causa bootstrap repetido. O token não atravessa o túnel,
não entra no histórico do navegador e nunca é registrado pelo `dl_conn`.
Falhas de leitura, validação, resgate ou cookie fecham o acesso (`502`/`503`).

## Hardening de borda

Doze controles na fronteira do daemon, todos configuráveis e todos com teste.
Nenhum deles altera o protocolo Nostr.

1. **`Authorization` nunca chega ao backend por padrão**
   (`internal/proxy/router.go`). `Authorization: Bearer <sessionID>` é uma
   credencial que o próprio `dl_conn` emitiu — `GetSessionID` a aceita como
   alternativa ao cookie de sessão. Encaminhá-la entrega a uma sessão viva, de
   escopo túnel inteiro, ao processo que estiver atrás do prefixo, que pode
   reusá-la contra as próprias rotas protegidas. Um backend que de fato deve
   receber a credencial do chamador declara `forwardAuthorization: true`
   (`internal/config/config.go`); `/local/<porta>/` não tem como declarar nada
   e sempre remove o header, porque ali o backend é escolhido por porta e não
   por uma decisão de confiança do operador.

2. **`Strict-Transport-Security`** (`max-age=63072000; includeSubDomains`) em
   `cmd/dl_conn/main.go`, enviado **apenas** quando a requisição chegou por
   HTTPS (`r.TLS != nil` ou `X-Forwarded-Proto: https`). Em acesso LAN em
   HTTP o header é ignorado pelo browser, e enviá-lo assim faria o browser
   recusar a origem em texto claro depois — exatamente o downgrade que o header
   existe para impedir, causado pelo próprio daemon.

3. **`Permissions-Policy`** com tudo negado por padrão, exceto
   `camera=(self)`: é o que o `qr_scanner.js` precisa para `getUserMedia` quando
   o usuário opta por ler o nsec de um QR code.

4. **Cookie `Partitioned` (CHIPS)** opcional
   (`auth.partitionedCookies`, padrão `false`). Todos os túneis efêmeros vivem
   sob o mesmo domínio registrável (`trycloudflare.com`), então um cookie de
   sessão sem particionamento emitido por um túnel é oferecido a todos os
   outros que o usuário abrir. Ligado, o atributo vale para o cookie de
   sessão, o cookie de serviço e o cookie de bootstrap do `dsh` — a mesma
   decisão de confiança, aplicada em conjunto.

5. **Rate limit em `/auth` — só de falhas** por endereço de cliente
   (`Cf-Connecting-Ip`, com `RemoteAddr` como fallback — nunca
   `X-Forwarded-For`, que qualquer um que alcance o daemon em LAN poderia
   forjar) **e** um bucket global 10× maior. Padrão: 10 req/s, burst de 20
   (`auth.rateLimitPerSec`, `auth.rateLimitBurst`). `429` com
   `Retry-After: 1`; buckets inativos são reciclados a cada 5 min
   (`internal/auth/failure_throttle.go`, `internal/auth/ratelimit.go`).

   **Por que só falhas (2026-12-11).** Atrás do Tailscale Funnel todo cliente
   chega como `127.0.0.1` (medido: `remote=127.0.0.1` no journal), então o
   bucket "por cliente" virou um bucket único: um estranho postando tokens
   lixo a 10 req/s fazia o token legítimo do dono, emitido pelo Nostr, levar
   `429` — um lockout sem credencial alguma. Adivinhar um token de 256 bits
   não é ameaça que um rate limit precise conter; o que um anônimo força é
   trabalho e volume de log. Por isso o token é consultado primeiro e **só a
   falha é cobrada**: um token válido nunca encontra o limitador, sem depender
   de header forjável. O log de throttling é amostrado (1 linha/s, com a
   contagem suprimida) para o journal não virar o recurso esgotado.
   Alternativa não adotada: confiar no `X-Forwarded-For` que o `tailscaled`
   regrava (o `ReverseProxy` dele com `Rewrite` descarta o do cliente) quando
   `RemoteAddr` é loopback — devolveria um bucket por cliente e o vínculo
   sessão-IP, mas exige medir no Funnel real e confiar em todo processo local
   que fale com `127.0.0.1:9099`.

6. **Telemetria com cache de 1 s e rate limit por sessão**
   (`internal/telemetry/handler.go`). Vários dashboards consultando no mesmo
   segundo recebiam a mesma codificação JSON refeita cada vez; a segunda
   chamada dentro da janela devolve os mesmos bytes. O limite é por sessão
   (1 req/s, burst de 5) — o custo é atribuível a uma sessão, e um cliente
   pode legitimamente ter mais de uma sem que uma consuma o orçamento da outra.

7. **`Sec-Fetch-Dest: iframe` deixou de ser navegação**
   (`internal/auth/login_redirect.go`). Um contexto aninhado não é lugar para
   uma página de login: quem emoldurou a requisição receberia um quadro com o
   HTML de login de outra pessoa, e o usuário nunca veria uma página acionável.
   A resposta é o `403` que toda não-navegação já recebia. O CSP da SPA já
   traz `frame-ancestors 'none'`; o que faltava era a metade que alcança os
   *outros* serviços da mesma origem. Com `auth.embedOrigin` ligado, a
   navegação de frame sem sessão recebe `401` com a página de
   `auth-required` em vez do `403` (ver
   [serviços embutidos](#serviços-embutidos-no-launcher-authembedorigin)).

8. **Anonimização de IP nos logs** (`internal/auth/logip.go`, padrão ligado).
   IPv4 truncado no prefixo de rede (`10.0.66.*`) e IPv6 nos primeiros 48 bits
   (`2001:db8:1234:*`) — o suficiente para correlacionar as requisições de um
   cliente, insuficiente para localizá-lo, e isso importa porque `journalctl`
   costuma ser exportado para Loki/Datadog/Sentry. `auth.logIPs: false` grava
   `[redacted]`. Vale para auth, proxy, portas dinâmicas e telemetria, pela
   mesma função.

9. **Credenciais do `dl_conn` nunca chegam ao backend**
   (`internal/proxy/credentials.go`). O proxy de serviços configurados
   repassava `dl_conn_session` e `dl_conn_embed` a todo backend — o mesmo
   segredo que o item 1 já impedia de vazar via `Authorization`. Um backend
   (ou um dispositivo de LAN comprometido, como HA ou Zigbee2MQTT) podia
   reusar a sessão pelo Funnel, onde o vínculo de IP não distingue ninguém.
   Agora o proxy remove os cookies `dl_conn_*` (sessão, embed, serviço,
   marcador de lançamento), `X-Dl-Conn-Token`, `X-Dl-Conn-StepUp` e os
   headers de identidade `Tailscale-User-*`/`Tailscale-App-Capabilities` (o
   listener também é alcançável sem passar pelo `tailscaled`), tanto em
   serviços quanto em `/local/<porta>/`.

10. **Cookie de sessão só vale same-origin ou em navegação segura**
    (`internal/auth/fetch_site.go`). `SameSite=Lax` não barra origens
    *same-site*: o PSL lista `ts.net`, não `*.ts.net`, então todo nó do
    tailnet (`<nó>.tailXXXX.ts.net`, com `tailscale serve`/Funnel) é o mesmo
    *site* que o `dl_conn`; no túnel nomeado, todo subdomínio irmão da zona.
    Uma página ali podia mandar POST a um serviço, ler a telemetria pelo CORS
    refletido ou abrir WebSocket de terminal (Zellij, dsh — cujo `Origin` o
    proxy remove com `originHost`) com a sessão do usuário. O cookie agora só
    conta com `Sec-Fetch-Site: same-origin`/`none`, em navegação GET/HEAD de
    qualquer origem (o clique no card do launcher) ou, sem fetch metadata
    (browsers antigos, apps nativos, handshake WebSocket do Chromium), quando
    o `Origin` está ausente ou é igual ao `Host`. `Authorization: Bearer` não é
    ambiente e não é afetado.

11. **Sem listagem de diretório** no servidor de arquivos da SPA
    (`cmd/dl_conn/static.go`): `/js/`, `/tests/`, `/vendor/` respondiam a
    árvore inteira a qualquer um. Diretório só é servido pelo `index.html`.

12. **`tunnel.listenAddress`** (padrão vazio = todas as interfaces, como
    antes). Toda frente suportada fala com `127.0.0.1`; `"127.0.0.1"` tira o
    daemon da LAN, onde ele respondia em HTTP puro a qualquer VLAN com
    accept no input (no n100, inclusive a de câmeras).

13. **Backend não escreve cookie do daemon.** O `ModifyResponse` dos serviços e
    do `/local/` descarta `Set-Cookie` com nome de cookie do dl_conn
    (`dl_conn_session`, `dl_conn_embed`, `dl_conn_svc`, `dl_conn_launch_*`):
    como todo serviço vive na origem do túnel, um backend podia fixar a sessão
    do navegador (`Path=/`) ou deslogar o usuário.
14. **Log de acesso segue `auth.logIPs`.** A linha `GET /… remote=` passa pelo
    mesmo `IPForLog` das decisões de auth, em vez de gravar o `RemoteAddr` cru.

O cookie da sessão de aparelho tem o prefixo `__Host-` (um nó irmão não o
grava com `Domain=tailXXXX.ts.net`); o legado `dl_conn_session` continua sem
ele até ser desligado.

**Pendentes (recomendados, não implementados):** a SPA servida pela própria
origem do túnel compartilha origem com todo serviço proxied, então um XSS em
qualquer backend lê o cofre do `localStorage` (PIN curto + PBKDF2 cai por
força bruta offline) e pode alcançar a SPA aberta via `window.open` — usar a
SPA do GitHub Pages para guardar a chave; e restringir `/local/<porta>/` por
allowlist agora que o daemon está na internet.

## Serviços embutidos no launcher (`auth.embedOrigin`)

O launcher no GitHub Pages tem URL fixa; a do túnel muda a cada restart. Com
`auth.embedOrigin` (padrão vazio = desligado) e o modo "Abrir serviços: Nesta
página" na SPA, o serviço abre num `<iframe>` sobre o launcher: os dados
continuam passando pelo túnel, mas a barra de endereço fica no launcher e o
hash carrega a rota (`#/frigate/review`), que sobrevive a reload e favorito.

**Por que um cookie novo.** Dentro de um frame cujo topo é outro site, toda
requisição ao túnel é *cross-site*: o `dl_conn_session` (`Lax`) nunca vai, e o
frame não teria sessão. O resgate de token dentro do frame (POST de
formulário com `Sec-Fetch-Dest: iframe` e `Origin` igual a `embedOrigin`)
emite `dl_conn_embed`: `SameSite=None; Partitioned; Secure; HttpOnly`. O
CHIPS amarra o cookie ao site do topo, então ele só existe em frames no
launcher, nunca numa aba normal. É um nome separado para que um browser sem
CHIPS (que descarta o `Partitioned`) não acabe com a sessão principal
rebaixada para `None`.

**O que substitui a proteção do `Lax`.** Com `None` o browser não recusa
mais anexar o cookie a requisições cross-site, então o servidor recusa
(`embedCookieUsable` em `internal/auth/embed.go`). O cookie só conta em:

- requisições `Sec-Fetch-Site: same-origin`, ou seja, tudo o que o app
  emoldurado faz;
- a navegação GET do próprio frame (cross-site por construção, mas método
  seguro e só renderizada onde `frame-ancestors` permite);
- requisições sem fetch metadata cujo `Origin` é o próprio túnel. É o caso do
  **handshake de WebSocket no Chromium**, que não manda `Sec-Fetch-Site`
  (medido no Chromium 152; o Firefox 155 manda `same-origin`).

Qualquer outra requisição (fetch/POST cross-site, inclusive do próprio
launcher) é tratada como sem sessão.

**Enquadramento.** Com a opção ligada, toda resposta proxied recebe
`Content-Security-Policy: frame-ancestors 'self' <embedOrigin>`; o
`X-Frame-Options` e o `frame-ancestors` do backend são removidos (o resto da
CSP dele é mantido), porque duas políticas se intersectam e um backend com
`frame-ancestors 'none'` continuaria inenquadrável. A SPA do daemon mantém
`frame-ancestors 'none'`.

**Bridge.** O launcher não lê a localização de um frame de outra origem. Uma
navegação de frame que devolve HTML recebe `<script src="/js/frame_bridge.js">`
como primeiro elemento do `<head>` (script externo, para passar numa CSP de
backend sem `'unsafe-inline'`), que avisa o launcher da rota por
`postMessage` com `targetOrigin = embedOrigin`. O launcher
(`web/js/embed_view.js`) só aceita mensagens da origem do túnel **e** da
janela do frame que ele criou (todos os serviços compartilham a origem), e a
rota passa por `sanitizeNext` antes de ir para o hash. Sem sessão, a navegação
do frame recebe uma página cujo único conteúdo é o bridge, anunciando
`auth-required`; o launcher pede um token novo pelo Nostr uma vez e, se o
daemon recusar de novo, para e explica em vez de entrar em loop.

**Frame sandboxed.** `allow-scripts allow-same-origin allow-forms
allow-popups allow-popups-to-escape-sandbox allow-downloads allow-modals`,
sem `allow-top-navigation`: o app emoldurado não navega o launcher, que
guarda a chave Nostr em memória. `allow-same-origin` só é seguro porque a
origem do frame (túnel) difere da do launcher. A CSP da SPA ganhou
`frame-src https://*.trycloudflare.com`.

**Limites conhecidos.**

- Todo o `https://<usuario>.github.io/*` é um único site para o CHIPS:
  qualquer outro repositório Pages do mesmo usuário compartilha a partição e
  pode enquadrar os serviços.
- Num browser sem CHIPS e com cookies de terceiros liberados, o
  `dl_conn_embed` é um cookie `None` comum; a regra acima continua barrando
  POST/fetch cross-site, e `frame-ancestors` continua barrando a renderização.
- Safari/iOS não foi testado.
- `/local/<porta>/` (portas dinâmicas) não recebe o bridge nem o
  `frame-ancestors`.

Validado na prática contra Frigate e Zigbee2MQTT reais (Chromium com cookies
de terceiros bloqueados e Firefox): render, APIs, snapshots, vídeo, os dois
WebSockets do Frigate, link direto pelo hash, rota acompanhando um clique no
app e renovação de sessão expirada.

## Superfície do token de autenticação

Um token de uso único em uma URL é um token no histórico do navegador, no log
de acesso do `cloudflared` e do serviço de destino, e no `Referer` de tudo que a
página de chegada carregar. A migração é `GET → POST`:

- **`POST /auth`** aceita `application/x-www-form-urlencoded` ou JSON
  (`{"token": "...", "redirect": "..."}`). A bifurcação importa porque a
  redenção agora é uma navegação top-level (form submission), não um
  `fetch()`:
  - **Form-POST** (a SPA monta `<form method="POST">` e chama
    `form.submit()`, `Sec-Fetch-Mode: navigate` + `Dest: document`) →
    `303 See Other` para o destino. O `Set-Cookie` da resposta cai em
    contexto first-party — o que importa é a navegação em si: o
    Chrome moderno descarta o `Set-Cookie` cross-origin de um `fetch()`,
    e sem isso a sessão não é estabelecida e o clique no card volta
    para o login. O token continua no corpo, nunca na URL.
  - **fetch-POST** (`Sec-Fetch-Mode` ≠ `navigate`) → `200` com
    `{"redirect": "..."}`, para que `fetch()` saiba para onde ir sem
    seguir um `302` que lhe entregaria o shell da SPA.

  A SPA redenciona via `web/js/api_client.js` e o navegador termina em
  uma URL **sem credencial alguma**: o cookie emitido pelo resgate é
  o que autoriza, e o link pode ser favoritado, compartilhado ou
  aberto em nova aba sem carregar segredo.
- **`X-Dl-Conn-Token`** (qualquer método) atende clientes sem cookie jar —
  apps nativos, scripts. É credencial de portador, então só tem sentido sobre o
  TLS do túnel, e nunca é encaminhada para um serviço.
- **`GET /auth?token=…`** continua funcionando durante a janela de depreciação
  e responde `Sunset: Wed, 01 Jul 2026 00:00:00 GMT` e
  `Warning: 299 - "Use POST /auth or the X-Dl-Conn-Token header…"`. Quem não
  ler `Sunset` ainda assim fica sabendo.

Falha de redenção por POST não é beco sem saída: a SPA abre o destino mesmo
assim, e sem sessão o daemon leva o browser à página de login — exatamente onde
um clique não autenticado já levava.

## Step-up auth

Uma sessão roubada concede acesso de escopo túnel inteiro durante toda a janela
(`auth.sessionTTL`, 4 h por padrão). Para rotas que o operador considerar
sensíveis, `auth.stepUpProtected` acrescenta uma segunda prova, de vida curta:

- `POST /api/auth/stepup` emite a prova **para a sessão atual** (e apenas
  para ela; sem sessão, `401`; GET, `405` — emitir por GET deixaria um
  `<img>` de terceiros armar o privilégio com o cookie que o browser anexa).
- A prova é `HMAC-SHA256(sessionID ‖ segredo ‖ bucket de 5 min)`, comparada em
  tempo constante, e válida no bucket atual e no anterior — o grace period que
  evita um `401` por arredondamento de fronteira.
- O segredo é sorteado por processo e **nunca persistido**: um restart invalida
  as provas pendentes, que é o comportamento correto. (A fase 16 previa derivá-lo
  de `nostr.daemonKeypair`; essa opção não existe na config, e sorteio por
  processo é mais simples e igualmente sem estado em disco.)
- Cliente (`web/js/api_client.js`): a prova fica **só em memória**, some no
  lock/logout/troca de identidade, e é cunhada **sob demanda** — só após um
  `401`. Um operador que nunca ligou o step-up não paga uma requisição extra por
  poll, porque o `401` simplesmente nunca chega.

## Interruptores (`homeSwitches`)

`/api/home/switches` é a única rota do daemon que age no mundo físico. Aceita:

- a **sessão**, com as mesmas regras de cookie das demais rotas: um `POST`
  cross-site ou same-site não autentica;
- uma **chave só de interruptores**, para o launcher do GitHub Pages, que é
  cross-site e nunca envia o cookie. `POST /api/home/switches/key` a emite em
  troca de um token de descoberta **ainda não resgatado** (sem consumi-lo). Ela
  vive em memória nos dois lados, dura `auth.sessionTTL`, some no bloqueio da
  página e não abre mais nada.

O token de descoberta sozinho não aciona nada. O CORS responde `*` sem
`Allow-Credentials`: outra origem só entra apresentando a própria credencial.
`auth.stepUpProtected` não cobre esta rota. Remover um npub com
`dl_conn npubs remove` (ou editando a lista e recarregando) revoga as chaves,
tokens e sessões dele; reiniciar o daemon revoga tudo. Um aparelho pareado não
usa chave: assina cada pedido. O comando é um estado absoluto (`on: true|false`), nunca um
"alternar", para uma repetição não desfazer a anterior, e cada acionamento vai
para o log.

A mesma credencial também **abre a rede Zigbee** para novos dispositivos, sempre
limitada a 120 s por pedido (enquanto aberta, qualquer dispositivo ao alcance do
rádio entra), e **dá nome apenas a quem acabou de entrar** com o nome padrão
(o endereço IEEE). Renomear um dispositivo existente é recusado: quebraria o
Home Assistant, automações e os ajustes de `homeSwitches.devices`. O
`bridge/info` carrega segredos (como a chave da rede); só `permit_join` e
`permit_join_end` são lidos, e o payload nunca vai para log ou resposta.

Ela ainda **edita o título exibido** de cada interruptor
(`POST /api/home/switches/title`). O título fica no SQLite do daemon e nunca
chega ao zigbee2mqtt.

O daemon fala com o WebSocket do próprio zigbee2mqtt, então não guarda
credencial MQTT.

## Aparelhos pareados (dl-link v1)

O acesso é de **aparelhos**, não de npubs digitados no YAML. A norma é
`spec/LINK.md` do `dl_framework_nostr`; o `dl_conn` usa o app `dlconn` e a
biblioteca `linkserver` (`internal/devicelink`). A chave de servidor é a própria
chave do daemon, e `link.json` (diretório de estado, 0600) guarda aparelhos,
códigos (só o hash), tickets e sessões.

- **Parear:** `dl_conn pair`, ou "Adicionar aparelho" em um aparelho já
  pareado. Código de uso único (10 min, no máximo 24 h). Todo aparelho pareado
  convida e gerencia. A página gera a chave sozinha e a guarda no IndexedDB,
  cifrada por uma chave AES não exportável; **não há nsec na página**.
- **Pedidos assinados:** `X-Nostr-Auth` (NIP-98), janela de ±60 s, sem repetição.
  Vale nas rotas `/v1/*` e na API do próprio daemon (`/api/*`); **nunca** abre um
  serviço: para isso só o cookie de sessão.
- **Sessão:** `POST /v1/session` assinado devolve um ticket de 120 s, gasto em
  `POST /auth`, que responde 303 com `__Host-dl_session`. Dentro do iframe do
  `embedOrigin`, o cookie é o `dl_conn_embed`, com as regras do modo embutido.
- **Limites:** 4 h de ociosidade (`auth.sessionTTL`) e 24 h no total
  (`auth.sessionMaxAge`). A configuração só reduz. A sessão continua presa ao
  endereço do cliente e morre quando o daemon reinicia.
- **Remoção:** encerra na hora as sessões, os WebSockets e os downloads em
  andamento do aparelho (`SessionManager.Guard`); pela linha de comando, em até
  1 s. Um WebSocket aberto também cai quando a sessão vence ou é encerrada.
- **Nada disso chega ao backend:** `credentials.go` remove `__Host-dl_session`,
  `X-Nostr-Auth` e um `Authorization: Bearer` que seja sessão do daemon (mesmo
  com `forwardAuthorization`), e um backend não consegue gravar o cookie.
- **Precedência de `/v1`:** `/auth` é sempre do daemon. Nas rotas exatas do
  dl-link, um pedido assinado (ou o preflight de uma origem listada) é do
  daemon; sem assinatura, um serviço configurado que reivindique o caminho vence.
  Fora dessas rotas nada muda.
- **CORS:** só as origens de `link.webOrigins` e `auth.embedOrigin`, sem
  `Allow-Credentials`. A telemetria e os interruptores mantêm o CORS que já
  tinham, que continua exigindo credencial própria.

### Acesso antigo por npub (`auth.legacyNpubs`, marcado LEGACY-NPUB)

A allowlist, o handshake por DM kind 4 (formato inalterado, o `dl_store` depende
dele) e os tokens de uso único continuam enquanto `auth.legacyNpubs` for
verdadeiro. Sem a chave no YAML, é verdadeiro quando `authorizedNpubs` não está
vazio, e o daemon avisa no log. Desligado, DMs são descartadas em silêncio e
tokens são recusados. Essas sessões têm o mesmo teto de 24 h, e remover o npub
encerra as dele.

**Limite conhecido:** a chave do aparelho fica ao alcance de um script que rode
na mesma origem (um XSS na página poderia usá-la, não exportá-la). Os serviços
proxiados dividem a origem do daemon e são confiáveis por premissa, como antes.

## Ciclo de vida da chave

A `nsec` decodificada é o único estado do processo que não deve sobreviver ao
seu uso. `cmd/dl_conn/main.go` copia o segredo decodificado para um buffer
próprio, entrega ao construtor do cliente e **zera esse buffer** na volta — no
caminho de erro inclusive, que é justamente o que uma chave mal configurada
toma. `nostr.DeriveKeyPair` instala um finalizador que descarta a referência à
chave privada quando o keypair se torna inalcançável.

**O que isso não é:** uma garantia. String em Go é imutável, então as cópias
que a config e a flag `--nsec` deixaram no heap permanecem até o GC, e zerar
memória exigiria `unsafe`. Contra quem tem `ptrace` nada disso vale — a chave é
legitimamente carregada em algum momento. O escopo honesto é "o daemon deixa de
segurar a chave depois do uso", não "a chave não pode ser lida de
`/proc/<pid>/mem`". O mesmo vale para o lado do browser: ver
[security.md do cofre](08-session-vault-auth.md) para o que é garantido lá.

## Onde isso vive no código

- `internal/devicelink/` (dl-link: rotas, sessões, lado Nostr), `internal/auth/ticket.go`,
  `web/js/device_link.js`, `web/js/device_ui.js`
- `internal/auth/ratelimit.go`, `internal/auth/logip.go`,
  `internal/auth/stepup.go`, `internal/auth/handler.go`,
  `internal/auth/login_redirect.go`, `internal/auth/session.go`,
  `internal/auth/embed.go` (cookie e regras do modo embutido),
  `internal/auth/failure_throttle.go` (limite só de falhas em `/auth`),
  `internal/auth/fetch_site.go` (cookie de sessão vs. `Sec-Fetch-Site`)
- `internal/proxy/credentials.go` (remoção das credenciais do daemon antes do
  backend), `cmd/dl_conn/static.go` (sem listagem de diretório)
- `internal/proxy/router.go` (remoção de `Authorization`), `internal/proxy/dynamic_ports.go`,
  `internal/proxy/embed.go` (`frame-ancestors`, injeção do bridge)
- `web/js/embed_view.js`, `web/js/frame_bridge.js` (modo embutido no launcher)
- `internal/telemetry/handler.go` (cache + rate limit)
- `internal/homeswitch/` e `web/js/home_switches.js` (interruptores)
- `cmd/dl_conn/main.go` (headers, roteamento, zeragem da chave)
- `internal/nostr/crypto.go` (finalizador do keypair)
- `web/js/api_client.js` (redenção via POST, prova de step-up)

Relacionado: [sync.md](sync.md), [architecture.md](architecture.md),
[environment.md](environment.md) (reprodutibilidade de build como parte da
cadeia de suprimentos).
