---
type: task
phase: 18
status: completed
title: "Fase 18: adicionar dispositivos Zigbee pelo painel"
description: "Abrir a rede Zigbee e nomear dispositivos novos pelo cartão Interruptores."
timestamp: 2026-12-27T00:00:00Z
---

# Fase 18 — Adicionar dispositivos Zigbee

Regras de segurança em [security.md](../concepts/security.md#interruptores-homeswitches).

- [x] Abrir e fechar a rede (120 s) e acompanhar quem entra (`internal/homeswitch/pairing.go`).
- [x] Nomear só dispositivos recém-adicionados, preservando o estado conhecido.
- [x] Painel no cartão "Interruptores" e simulação no harness.
- [x] Testes Go e JS com bridge falsa (nunca contra o zigbee2mqtt real).
- [x] Título editável por interruptor, só no painel (`switch_titles`, `internal/homeswitch/titles.go`).
- [x] Visão em lista ou grade (`dl_conn_switches_view`, apagada no "apagar tudo").
