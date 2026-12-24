window.__ModuleLoader__.load({
	id: "@dl/modsel",
	factory: (require) => {
		var module = { exports: {} };
		var exports = module.exports;
		Object.defineProperty(exports, Symbol.toStringTag, { value: "Module" });
		const React = require("react");
		let styleInjected = false;
		const CSS = `\n.msx-root{position:relative;display:inline-flex}\n.msx-trigger{min-width:0;max-width:220px;height:28px;color:var(--dsw-alias-label-secondary);cursor:pointer;background:0 0;border:none;border-radius:24px;outline:none;align-items:center;gap:4px;padding:0 4px 0 8px;font-size:13px;font-weight:500;line-height:20px;display:flex}\n.msx-trigger:hover:not(:disabled){background:var(--dsw-alias-interactive-bg-hover)}\n.msx-trigger:focus-visible{box-shadow:0 0 0 2px var(--dsw-alias-border-l3)}\n.msx-trigger:disabled{color:var(--dsw-alias-label-dimmed);cursor:default}\n.msx-triggerLabel{text-overflow:ellipsis;white-space:nowrap;min-width:0;overflow:hidden}\n.msx-triggerEffort{color:var(--dsw-alias-label-caption);flex:none}\n.msx-chevron{color:var(--dsw-alias-label-caption);flex:none;transition:transform .12s}\n.msx-chevronOpen{transform:rotate(180deg)}\n.msx-backdrop{position:fixed;inset:0;background:var(--dsw-alias-scrim,rgba(0,0,0,.5));display:flex;align-items:flex-start;justify-content:center;padding:8vh 16px 16px;z-index:1000}\n.msx-modal{background:var(--dsw-specific-menu);border:1px solid var(--dsw-alias-border-inverted);border-radius:12px;box-shadow:var(--dsw-shadow-lv3);color:var(--dsw-alias-label-primary);width:min(560px,92vw);max-height:min(72vh,760px);display:flex;flex-direction:column;overflow:hidden}\n.msx-header{display:flex;align-items:center;justify-content:space-between;padding:12px 14px;border-bottom:1px solid var(--dsw-alias-border-l3)}\n.msx-title{font-size:14px;font-weight:600}\n.msx-close{background:0 0;border:none;color:var(--dsw-alias-label-caption);cursor:pointer;border-radius:8px;padding:4px;display:flex}\n.msx-close:hover{background:var(--dsw-alias-interactive-bg-hover)}\n.msx-search{display:flex;align-items:center;gap:8px;padding:8px 14px;border-bottom:1px solid var(--dsw-alias-border-l3);color:var(--dsw-alias-label-caption)}\n.msx-searchIcon{flex:none}\n.msx-input{flex:1;background:0 0;border:none;outline:none;color:var(--dsw-alias-label-primary);font-size:14px;line-height:20px;min-width:0}\n.msx-input::placeholder{color:var(--dsw-alias-label-tertiary)}\n.msx-body{overflow-y:auto;padding:6px;flex:1;scrollbar-width:thin;scrollbar-color:var(--dsw-alias-scrollbar-bg-l2) transparent}\n.msx-body::-webkit-scrollbar{width:10px}\n.msx-body::-webkit-scrollbar-thumb{background:var(--dsw-alias-scrollbar-bg-l2);border-radius:8px}\n.msx-backRow{display:flex;align-items:center;width:100%;text-align:left;background:0 0;border:none;cursor:pointer;color:var(--dsw-alias-label-caption);font-size:12px;font-weight:500;padding:6px 10px 8px;border-radius:8px}\n.msx-backRow:hover{background:var(--dsw-alias-interactive-bg-hover);color:var(--dsw-alias-label-primary)}\n.msx-groupTitle{padding:8px 10px 4px;font-size:11px;font-weight:600;letter-spacing:.04em;text-transform:uppercase;color:var(--dsw-alias-label-tertiary);background:0 0;border:none;width:100%;text-align:left;font-family:inherit;cursor:pointer;border-radius:8px}\n.msx-groupTitle:hover{color:var(--dsw-alias-label-secondary)}\n.msx-groupTitleActive{color:var(--dsw-alias-state-accent,var(--dsw-alias-label-primary))}\n.msx-option{display:flex;align-items:center;justify-content:space-between;gap:10px;width:100%;text-align:left;padding:8px 10px;border-radius:8px;background:0 0;border:none;cursor:pointer;color:var(--dsw-alias-label-primary)}\n.msx-option:hover,.msx-option:focus-visible{background:var(--dsw-alias-interactive-bg-hover);outline:none}\n.msx-optionActive{background:var(--dsw-alias-interactive-bg-hover)}\n.msx-optionSelected{background:var(--dsw-alias-interactive-bg-hover)}\n.msx-optionText{display:flex;flex-direction:column;min-width:0}\n.msx-optionName{font-size:14px;font-weight:500;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}\n.msx-optionDesc{font-size:12px;color:var(--dsw-alias-label-tertiary);margin-top:2px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}\n.msx-badge{flex:none;font-size:10px;font-weight:700;letter-spacing:.03em;text-transform:uppercase;color:#2ea96f;background:rgba(46,169,111,0.16);border:1px solid rgba(46,169,111,0.35);border-radius:6px;padding:1px 6px;line-height:16px}\n.msx-check{color:var(--dsw-alias-state-accent,var(--dsw-alias-label-primary));flex:none}\n.msx-empty,.msx-status{padding:18px;color:var(--dsw-alias-label-tertiary);font-size:13px;text-align:center}\n`;
		function ensureCss() {
			if (styleInjected || typeof document === "undefined") return;
			styleInjected = true;
			const s = document.createElement("style");
			s.textContent = CSS;
			document.head.appendChild(s);
		}
		const Fragment = React.Fragment;
		function Svg(children, opts) {
			return React.createElement("svg", {
				viewBox: "0 0 16 16", width: opts && opts.size ? opts.size : 16, height: opts && opts.size ? opts.size : 16,
				className: opts && opts.className, fill: "none", stroke: "currentColor", strokeWidth: 1.5,
				strokeLinecap: "round", strokeLinejoin: "round"
			}, children);
		}
		const IconSearch = (c) => Svg([React.createElement("circle", { cx: 7, cy: 7, r: 5 }), React.createElement("line", { x1: 11, y1: 11, x2: 14.5, y2: 14.5 })], c);
		const IconCheck = (c) => Svg([React.createElement("path", { d: "M3.5 8.5l3 3 6-7" })], c);
		const IconClose = (c) => Svg([React.createElement("line", { x1: 4, y1: 4, x2: 12, y2: 12 }), React.createElement("line", { x1: 12, y1: 4, x2: 4, y2: 12 })], c);
		const IconChevron = (c) => Svg([React.createElement("path", { d: "M3.5 5.5L8 10l4.5-4.5" })], c);
		const IconLeft = (c) => Svg([React.createElement("path", { d: "M9.5 4L5.5 8l4 4" })], c);

		function buildSelection(group, model) {
			return {
				provider: group.id,
				model: model.id,
				...(model.reasoning && model.reasoning.defaultEffort !== undefined ? { reasoningEffort: model.reasoning.defaultEffort } : {})
			};
		}
		function isFree(model) { return (model.name || "").toLowerCase().indexOf("free") !== -1; }

		function ModelModal(props) {
			const { state, select, onClose, t } = props;
			const [query, setQuery] = React.useState("");
			const [providerFilter, setProviderFilter] = React.useState(null);
			const [active, setActive] = React.useState(0);
			const [busy, setBusy] = React.useState(false);
			const inputRef = React.useRef(null);
			const listRef = React.useRef(null);
			const q = query.trim().toLowerCase();
			const matches = [];
			state.groups.forEach((g) => {
				if (providerFilter && g.id !== providerFilter) return;
				g.models.forEach((m) => {
					const hay = ((m.name || "") + " " + (m.description || "") + " " + (g.name || "")).toLowerCase();
					if (q && hay.indexOf(q) === -1) return;
					matches.push({ group: g, model: m, selection: buildSelection(g, m), key: g.id + "/" + m.id });
				});
			});
			const flat = [];
			const visibleGroups = [];
			state.groups.forEach((g) => {
				if (providerFilter && g.id !== providerFilter) return;
				const items = matches.filter((m) => m.group.id === g.id);
				if (items.length) { visibleGroups.push({ group: g, items }); items.forEach((m) => flat.push(m)); }
			});
			const idxOf = new Map();
			flat.forEach((m, i) => idxOf.set(m.key, i));
			const activeIdx = Math.max(0, Math.min(active, flat.length - 1));
			React.useEffect(() => { setActive(0); }, [q, providerFilter]);
			React.useEffect(() => { if (inputRef.current) inputRef.current.focus(); }, []);
			const choose = (sel) => {
				if (busy) return;
				setBusy(true);
				Promise.resolve(select(sel)).then((ok) => { setBusy(false); if (ok !== false) onClose(); }).catch(() => setBusy(false));
			};
			const onKeyDown = (e) => {
				if (e.key === "Escape") { e.preventDefault(); onClose(); return; }
				if (e.key === "ArrowDown") { e.preventDefault(); setActive((i) => Math.min(i + 1, flat.length - 1)); return; }
				if (e.key === "ArrowUp") { e.preventDefault(); setActive((i) => Math.max(i - 1, 0)); return; }
				if (e.key === "Enter") { e.preventDefault(); const m = flat[activeIdx]; if (m) choose(m.selection); return; }
			};
			const renderRow = (m) => {
				const idx = idxOf.get(m.key);
				const isActive = idx === activeIdx;
				const selected = state.current && state.current.provider === m.group.id && state.current.model === m.model.id;
				return React.createElement("button", {
					type: "button", key: m.key,
					className: "msx-option" + (isActive ? " msx-optionActive" : "") + (selected ? " msx-optionSelected" : ""),
					role: "option", "aria-selected": !!selected, disabled: busy,
					onClick: () => choose(m.selection), onMouseEnter: () => setActive(idx),
					ref: (el) => { if (isActive && el && listRef.current) el.scrollIntoView({ block: "nearest" }); }
				},
					isFree(m.model) ? React.createElement("span", { className: "msx-badge" }, "Free") : null,
					React.createElement("span", { className: "msx-optionText" },
						React.createElement("span", { className: "msx-optionName" }, m.model.name),
						m.model.description ? React.createElement("span", { className: "msx-optionDesc" }, m.model.description) : null
					),
					selected ? React.createElement(IconCheck, { className: "msx-check" }) : null
				);
			};
			return React.createElement("div", {
				className: "msx-backdrop",
				onMouseDown: (e) => { if (e.target === e.currentTarget) onClose(); }
			},
				React.createElement("div", { className: "msx-modal", role: "dialog", "aria-modal": "true", onKeyDown: onKeyDown, onMouseDown: (e) => e.stopPropagation() },
					React.createElement("div", { className: "msx-header" },
						React.createElement("div", { className: "msx-title" }, t("menu.model") || "Model"),
						React.createElement("button", { type: "button", className: "msx-close", onClick: onClose, "aria-label": "Close" }, IconClose())
					),
					React.createElement("div", { className: "msx-search" },
						IconSearch({ className: "msx-searchIcon" }),
						React.createElement("input", { ref: inputRef, className: "msx-input", type: "text", value: query, placeholder: "Search models\u2026", "aria-label": "Search models", onChange: (e) => setQuery(e.target.value) })
					),
					React.createElement("div", { className: "msx-body", ref: listRef },
						state.status === "loading" && state.groups.length === 0
							? React.createElement("div", { className: "msx-status" }, t("status.loading") || "Loading\u2026") : null,
						providerFilter ? React.createElement("button", { type: "button", className: "msx-backRow", onClick: () => setProviderFilter(null) },
							React.createElement("span", { className: "msx-searchIcon", style: { display: "inline-flex" } }, IconLeft({ size: 14 })),
							"All providers"
						) : null,
						flat.length === 0 && state.status !== "loading"
							? React.createElement("div", { className: "msx-empty" }, q ? ("No models match \u201C" + query + "\u201D") : (t("empty.models") || "No models available."))
							: null,
						visibleGroups.map((vg) => React.createElement("div", { key: vg.group.id, className: "msx-group" },
							React.createElement("button", {
								type: "button", className: "msx-groupTitle" + (providerFilter === vg.group.id ? " msx-groupTitleActive" : ""),
								onClick: () => setProviderFilter(providerFilter === vg.group.id ? null : vg.group.id),
								"aria-pressed": providerFilter === vg.group.id
							}, vg.group.name),
							vg.items.map(renderRow)
						))
					)
				)
			);
		}

		function ModelSeat(props) {
			const { locked, available, directory, load, select } = props;
			const tLocal = props.t || ((k) => k);
			const [open, setOpen] = React.useState(false);
			const state = React.useSyncExternalStore(
				(fn) => directory.subscribe(fn),
				() => directory.getSnapshot()
			);
			React.useEffect(() => { if (available) load(); }, [available, load]);
			const choices = state.groups.flatMap((g) => g.models.map((m) => ({ group: g, model: m, selection: buildSelection(g, m) })));
			const currentIndex = state.current == null ? -1 : choices.findIndex((c) => c.selection.provider === state.current.provider && c.selection.model === state.current.model);
			const currentChoice = choices[currentIndex];
			const reasoning = currentChoice ? currentChoice.model.reasoning : undefined;
			const effectiveEffort = state.current ? (state.current.reasoningEffort != null ? state.current.reasoningEffort : (reasoning ? reasoning.defaultEffort : undefined)) : (reasoning ? reasoning.defaultEffort : undefined);
			const effortLabel = reasoning === undefined ? undefined : (effectiveEffort === undefined ? (tLocal("effort.providerDefault") || "Default") : (reasoning.efforts.find((e) => e.id === effectiveEffort) ? reasoning.efforts.find((e) => e.id === effectiveEffort).name : effectiveEffort));
			const modelLabel = currentChoice ? currentChoice.model.name : (tLocal("trigger.fallback") || "Select model");
			const triggerLabel = effortLabel === undefined ? modelLabel : (modelLabel + " \u00B7 " + effortLabel);
			const triggerAria = currentChoice === undefined ? (tLocal("trigger.selectAria") || "Select model") : (effortLabel === undefined ? (tLocal("trigger.aria", { model: modelLabel }) || ("Select model, current " + modelLabel)) : (tLocal("trigger.ariaEffort", { model: modelLabel, effort: effortLabel }) || ("Select model, current " + modelLabel + ", reasoning effort " + effortLabel)));
			const show = () => { if (!available) return; setOpen(true); load(); };
			return React.createElement(Fragment, null,
				React.createElement("button", {
					type: "button", className: "msx-trigger",
					"aria-label": triggerAria, "aria-haspopup": "dialog", "aria-expanded": open, title: triggerLabel, disabled: locked,
					onClick: () => { if (open) setOpen(false); else show(); }
				},
					React.createElement("span", { className: "msx-triggerLabel" }, modelLabel),
					effortLabel !== undefined ? React.createElement("span", { className: "msx-triggerEffort" }, effortLabel) : null,
					React.createElement(IconChevron, { className: "msx-chevron" + (open ? " msx-chevronOpen" : "") })
				),
				open ? React.createElement(ModelModal, { state: state, select: select, onClose: () => setOpen(false), t: tLocal }) : null
			);
		}

		function apply(ctx) {
			const slots = ctx.slots, models = ctx.modelDirectories, sessions = ctx.sessions, locale = ctx.locale;
			if (slots === undefined || models === undefined || sessions === undefined || locale === undefined) return;
			ensureCss();
			slots.inject("conversation.input.model", () => slots.register({
				name: "conversation.input.model",
				locale: "model",
				inject: (sessionId) => {
					const directory = models.directoryFor(sessionId);
					const available = sessions.subagentAddress(sessionId) === undefined;
					return {
						available: available,
						directory: directory.store,
						load: () => { if (available) directory.load().catch(() => {}); },
						select: (sel) => available ? directory.select(sel).then(() => true, () => false) : Promise.resolve(false)
					};
				}
			}, (props) => ModelSeat(props)));
		}

		module.exports = { apply, inject: ["locale", "sessions", "slots", "modelDirectories"] };
		return module.exports;
	}
});
