{ buildGoModule, cloudflared, makeWrapper, lib, ... }:

let
  version = "0.2.0";
in
buildGoModule {
  pname = "dl_conn";
  inherit version;

  src = ./.;
  subPackages = [ "cmd/dl_conn" ];
  # NOT VERIFIED with the dl-link library: go.mod replaces it with a local path
  # that the sandbox cannot see (docs/migracao-dl-link.md).
  vendorHash = "sha256-ZmYOkqjJSWQB035+inDuDpiwo6C3ZyQyFJH2aqDfqAg=";
  ldflags = [ "-X main.version=${version}" ];

  nativeBuildInputs = [ cloudflared makeWrapper ];

  # Bundle the SPA so the package is self-contained: web/ is the frontend the
  # daemon serves via http.FileServer, and shipping it inside $out/share/web
  # means `nixos-rebuild switch` alone keeps the dashboard in lockstep with
  # the Go binary — no manual `rsync` to the StateDirectory after each bump.
  # The daemon looks at DL_CONN_WEB_DIR first and falls back to ./web for the
  # local dev flow (`go run ./cmd/dl_conn` from the worktree).
  postInstall = ''
    mkdir -p $out/share
    cp -r $src/web $out/share/web
    wrapProgram $out/bin/dl_conn \
      --prefix PATH : ${lib.makeBinPath [ cloudflared ]}
  '';

  meta = with lib; {
    description = "Go daemon exposing local services via Cloudflare Tunnel + Nostr signaling";
    mainProgram = "dl_conn";
    platforms = platforms.linux;
  };
}
