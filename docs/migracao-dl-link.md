# Migração para aparelhos pareados (dl-link v1)

O `dl_conn` deixa de pedir npub no YAML e nsec na página. Cada aparelho é
pareado uma vez e pode ser removido sozinho.

## Ordem da atualização

1. **Atualize o daemon** sem mexer no config. Com `authorizedNpubs` preenchido, o
   login antigo continua funcionando (há um aviso no log).
2. **Confira o diretório de estado.** `link.json` precisa persistir e ser
   gravável. No NixOS é `/var/lib/dl-conn`. Se o config fica em pasta só de
   leitura e não há `$STATE_DIRECTORY`, use `link.stateDir` ou `--state-dir`.
3. **Pareie cada aparelho uma vez.** No servidor: `dl_conn pair` (no NixOS,
   `sudo dl-conn-ctl pair`; ou
   `sudo dl-conn-ctl admin tui`, que faz o mesmo numa tela). Abra o link ou leia o QR no aparelho, ou digite o
   código em "Conectar aparelho". Depois do primeiro, use "Adicionar aparelho".
4. **Página no GitHub Pages:** publique a nova cópia e ponha a origem dela em
   `link.webOrigins` (ou `auth.embedOrigin`).
5. **Desligue o legado** quando ninguém mais precisar dele:

   ```yaml
   auth:
     legacyNpubs: false
   ```

   **Atenção:** o `dl_store` usa o handshake por DM do legado. Só desligue depois
   que ele também migrar. Para tirar uma pessoa antes disso:
   `dl_conn npubs remove <npub>` (encerra as sessões dela).

## O que muda para quem usa

- As sessões caem uma vez na atualização; duram no máximo 24 h.
- Uma página que já tinha o cofre com nsec continua abrindo com PIN enquanto o
  legado estiver ligado, e oferece conectar como aparelho.
- "Aparelho removido": conecte de novo com um código novo.

## Funnel (Tailscale)

No lugar dos serviços `tailscaled-dl-conn` e `tailscale-funnel-dl-conn` feitos à
mão, use o módulo da biblioteca (`docs/funnel-nixos.md` do
`dl_framework_nostr`): um nó próprio, porta 443, só a porta do app.

```nix
services.dl-link.nodes.dl-conn = {
  port = 9099;
  service = "dl-conn.service";
  authKeyFile = config.sops.secrets."tailscale/dl-conn-authkey".path;
};
```

Com `tunnel.mode: external`, `publicURL: https://dl-conn.<tailnet>.ts.net` e
`listenAddress: 127.0.0.1`. Mantenha a pasta de estado e o `hostname` do nó para
não mudar o endereço; a porta 8443 sem destino é desligada pelo módulo.

## Dependência local da biblioteca (temporária)

O `go.mod` aponta para `/home/lluz/dev/dl_framewoek_nostr/server/go` por
`replace`, em um commit só dele ("chore(deps): use the local dl-link library").
Quando a biblioteca for publicada:

1. reverta esse commit (ou apague o `replace` e rode
   `go get github.com/lluz55/dl_framework_nostr@<versão>`);
2. atualize o `vendorHash` em `dl-conn.nix` (o `go.mod` ganhou o Bubble Tea
   da tela de administração).

**Até lá o build do Nix não funciona:** o sandbox não enxerga o caminho local, e
o `vendorHash` atual não foi verificado.

O cliente da página é o arquivo versionado `web/vendor/dl-link-<versão>.mjs`,
gerado por `scripts/vendor-dl-link.sh <pasta-da-biblioteca>`.
