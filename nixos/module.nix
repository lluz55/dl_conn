{ self ? null }:
{ config, lib, pkgs, ... }:

with lib;

let
  cfg = config.services.dl-conn;

  yamlFormat = pkgs.formats.yaml {};

  defaultPackage =
    if self != null && self ? packages.${pkgs.stdenv.hostPlatform.system}.default then
      self.packages.${pkgs.stdenv.hostPlatform.system}.default
    else
      pkgs.callPackage ../dl-conn.nix { cloudflared = pkgs.cloudflared; };

  # Generate config YAML if settings are provided and no custom configFile is set
  generatedConfigFile = yamlFormat.generate "dl-conn-config.yaml" cfg.settings;

  finalConfigFile =
    if cfg.configFile != null then
      cfg.configFile
    else
      generatedConfigFile;

  prometheusArgs = lib.optionals cfg.prometheus.enable [
    "--prometheus-enabled"
    "--prometheus-listen-address" cfg.prometheus.listenAddress
    "--prometheus-port" (toString cfg.prometheus.port)
  ];
in
{
  options.services.dl-conn = {
    enable = mkEnableOption "dl_conn daemon (Cloudflare Tunnel + Nostr Signaling Gateway)";

    package = mkOption {
      type = types.package;
      default = defaultPackage;
      defaultText = literalExpression "pkgs.dl_conn";
      description = mdDoc "The dl_conn package to use.";
    };

    settings = mkOption {
      type = types.attrsOf types.anything;
      default = {};
      description = mdDoc ''
        Declarative configuration for dl_conn. Used to generate the configuration file when `configFile` is not specified.
        See `config.example.yaml` for reference.
      '';
      example = literalExpression ''
        {
          nostr = {
            relays = [
              "wss://relay.damus.io"
              "wss://nos.lol"
              "wss://relay.nostr.band"
              "wss://relay.primal.net"
              "wss://nostr.mom"
            ];
            authorizedNpubs = [
              "npub1pjatm6grg542qqyvtzyyvkd7ehue28rtsjh45ss7008s38ls9zhq5tlw2p"
            ];
          };
          tunnel = {
            listenPort = 9099;
          };
          services = [
            {
              id = "hass";
              name = "Home Assistant";
              prefix = "/hass";
              target = "http://10.0.66.1:8123";
              websocket = true;
            }
          ];
        }
      '';
    };

    configFile = mkOption {
      type = types.nullOr (types.either types.path types.str);
      default = null;
      description = mdDoc "Path to an existing YAML configuration file. If null, configuration is generated from `settings`.";
    };

    secretFile = mkOption {
      type = types.nullOr (types.either types.path types.str);
      default = null;
      description = mdDoc ''
        Path to the Nostr nsec secret file (e.g. from sops-nix or agenix).
        The daemon reads the nsec from this file at runtime via `--nsec-file`.
      '';
      example = "/run/secrets/nostr/dl-conn-key";
    };

    tunnelTokenFile = mkOption {
      type = types.nullOr (types.either types.path types.str);
      default = null;
      description = mdDoc ''
        Path to the connector token of a named Cloudflare Tunnel (e.g. from
        sops-nix). Loaded as a systemd credential, so it may stay root-owned
        and mode 0400, and passed via `--tunnel-token-file`. Only used with
        `tunnel.mode = "named"` and `tunnel.publicURL` in the configuration.
      '';
      example = "/run/secrets/dl-conn/cloudflare-tunnel-token";
    };

    environmentFile = mkOption {
      type = types.nullOr (types.either types.path types.str);
      default = null;
      description = mdDoc "Environment file containing environment variables (e.g. DL_CONN_NOSTR_NSEC).";
    };

    stateDir = mkOption {
      type = types.str;
      default = "/var/lib/dl-conn";
      description = mdDoc ''
        Directory of the paired devices (`link.json`). It must persist across
        rebuilds.
      '';
    };

    legacyNpubs = mkOption {
      type = types.nullOr types.bool;
      default = null;
      description = mdDoc ''
        Keep the old npub handshake and its one-time tokens (`auth.legacyNpubs`).
        `null` leaves the configuration file in charge: on while
        `nostr.authorizedNpubs` is not empty.

        To publish the daemon with Tailscale Funnel, use the dl-link library's
        module, one node per app, instead of hand-written units:
        `services.dl-link.nodes.dl-conn = { port = 9099; service = "dl-conn.service"; };`
        (public port 443, only the app port reachable), with `tunnel.mode =
        "external"` and `tunnel.publicURL` set. See docs/migracao-dl-link.md.
      '';
    };

    servicesDir = mkOption {
      type = types.nullOr (types.either types.path types.str);
      default = null;
      description = mdDoc ''
        Path to a drop-in directory containing `*.yaml` service definitions.
        If set, passed via `--services-dir`.
      '';
      example = "/etc/dl-conn/services.d";
    };

    extraArgs = mkOption {
      type = types.listOf types.str;
      default = [];
      description = mdDoc "Extra command-line arguments to pass to dl_conn.";
    };

    prometheus = {
      enable = mkEnableOption "the loopback-only Prometheus metrics endpoint";

      listenAddress = mkOption {
        type = types.str;
        default = "127.0.0.1";
        description = mdDoc "Loopback address for the dl_conn Prometheus endpoint.";
      };

      port = mkOption {
        type = types.port;
        default = 9102;
        description = mdDoc "TCP port for the dl_conn Prometheus endpoint.";
      };
    };
  };

  config = mkIf cfg.enable {
    assertions = [
      {
        assertion = cfg.configFile != null || cfg.settings != {};
        message = "services.dl-conn: either `services.dl-conn.configFile` or `services.dl-conn.settings` must be configured.";
      }
      {
        assertion = !cfg.prometheus.enable || builtins.elem cfg.prometheus.listenAddress [ "127.0.0.1" "::1" "localhost" ];
        message = "services.dl-conn.prometheus.listenAddress must be loopback-only (127.0.0.1, ::1, or localhost).";
      }
    ];

    # "sudo dl-conn-ctl admin tui", or "... pair" and "... devices list": the
    # command line with the service's configuration, key and state. What writes
    # the state goes on as the owner of the state directory.
    environment.systemPackages = [
      (pkgs.writeShellScriptBin "dl-conn-ctl" ''
        exec ${cfg.package}/bin/dl_conn "$@" \
          --config ${finalConfigFile} \
          ${lib.optionalString (cfg.secretFile != null) "--nsec-file ${toString cfg.secretFile}"} \
          --state-dir ${lib.escapeShellArg cfg.stateDir}
      '')
    ];

    systemd.services.dl-conn = {
      description = "dl_conn — Cloudflare Tunnel + Nostr Signaling Gateway";
      wantedBy = [ "multi-user.target" ];
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];

      serviceConfig = {
        ExecStart = ''
          ${cfg.package}/bin/dl_conn \
            --config ${finalConfigFile} \
            --state-dir ${lib.escapeShellArg cfg.stateDir} \
            ${lib.optionalString (cfg.secretFile != null) "--nsec-file ${toString cfg.secretFile}"} \
            ${lib.optionalString (cfg.tunnelTokenFile != null) "--tunnel-token-file %d/cloudflare-tunnel-token"} \
            ${lib.optionalString (cfg.servicesDir != null) "--services-dir ${toString cfg.servicesDir}"} \
            ${lib.escapeShellArgs (prometheusArgs ++ cfg.extraArgs)}
        '';
        Restart = "always";
        RestartSec = "10s";
        ExecReload = "${pkgs.coreutils}/bin/kill -HUP $MAINPID";
        Environment = [
          "PATH=${lib.makeBinPath [ pkgs.cloudflared ]}"
          # SPA is bundled inside the package itself (cp -r web $out/share/web
          # in dl-conn.nix); the daemon reads DL_CONN_WEB_DIR and serves it
          # via http.FileServer. Leaving this unset makes the daemon fall back
          # to ./web, which is the local dev convention but wrong under
          # systemd where WorkingDirectory=/var/lib/dl-conn has no web/.
          "DL_CONN_WEB_DIR=${cfg.package}/share/web"
        ]
          ++ lib.optional (cfg.legacyNpubs != null)
            "DL_CONN_AUTH_LEGACYNPUBS=${boolToString cfg.legacyNpubs}";
        EnvironmentFile = lib.optional (cfg.environmentFile != null) cfg.environmentFile;
        # DynamicUser cannot read a root-owned secret directly; systemd copies
        # it into the per-unit credentials directory (%d) instead.
        LoadCredential = lib.optional (cfg.tunnelTokenFile != null)
          "cloudflare-tunnel-token:${toString cfg.tunnelTokenFile}";

        # Hardening
        DynamicUser = true;
        PrivateTmp = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        StateDirectory = "dl-conn";
        WorkingDirectory = "/var/lib/dl-conn";
        ReadWritePaths = lib.unique [ "/var/lib/dl-conn" cfg.stateDir ];
        # BindReadOnlyPaths (não ReadOnlyPaths) para que servicesDir funcione
        # quando o caminho vive sob /home/<user>/... — sob ProtectHome=true,
        # ReadOnlyPaths não atravessa o tmpfs que systemd monta sobre /home,
        # então o daemon nunca enxerga o diretório. BindReadOnlyPaths faz um
        # bind-mount explícito e bypassa essa camada — necessário para o
        # fluxo root-free onde o usuário escreve drop-ins em
        # ~/.config/dl-conn/services.d/ e o daemon recarrega via watcher
        # (3s, sem reload de unit, sem rotação do túnel). Para paths que já
        # estão sob /var/lib/dl-conn (default), o comportamento é idêntico
        # ao ReadOnlyPaths — bind-mount é estritamente mais permissivo, não
        # regredimos nada.
        BindReadOnlyPaths = lib.optional (cfg.servicesDir != null) (toString cfg.servicesDir);
      };
    };
  };
}

