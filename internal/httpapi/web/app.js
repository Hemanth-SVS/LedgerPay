const $ = (selector) => document.querySelector(selector);
const state = {
  transfer: null,
  pollTimer: null,
  pollDeadline: 0,
  afterID: "0",
  journalTotal: 0n,
  mandates: [],
  principal: null,
  mandatePreview: null,
};
const savedRequestKey = "ledgerpay.pendingTransfer";
const lastTransferKey = "ledgerpay.lastTransferID";

function formatRupees(paise) {
  let amount;
  try {
    amount = BigInt(String(paise));
  } catch {
    return "—";
  }
  const negative = amount < 0n;
  if (negative) amount = -amount;
  const whole = (amount / 100n).toLocaleString("en-IN");
  const fraction = String(amount % 100n).padStart(2, "0");
  return `${negative ? "−" : ""}₹${whole}.${fraction}`;
}

function parseAccount(input) {
  const value = input.trim();
  if (!/^\d+$/.test(value)) throw new Error("Account IDs must be positive whole numbers.");
  const accountID = Number(value);
  if (!Number.isSafeInteger(accountID) || accountID <= 0) throw new Error("Enter a valid account ID.");
  return accountID;
}

function parsePaise(input) {
  const value = input.trim();
  if (!/^(?:0|[1-9]\d*)(?:\.\d{1,2})?$/.test(value)) {
    throw new Error("Enter rupees with up to two decimal places, such as 10.00.");
  }
  const [whole, fraction = ""] = value.split(".");
  const paise = BigInt(whole) * 100n + BigInt(fraction.padEnd(2, "0"));
  if (paise <= 0n || paise > BigInt(Number.MAX_SAFE_INTEGER)) {
    throw new Error("Enter an amount above zero that fits the supported range.");
  }
  return Number(paise);
}

async function api(path, options = {}) {
  let response;
  try {
    response = await fetch(path, { ...options, headers: { ...(options.headers || {}) } });
  } catch {
    throw new Error("The LedgerPay gateway could not be reached. Check the connection and retry.");
  }
  const text = await response.text();
  let body = {};
  try {
    body = text ? JSON.parse(text) : {};
  } catch {
    body = { error: text || "Unexpected server response" };
  }
  if (!response.ok) {
    const error = new Error(body.error || `Request failed with HTTP ${response.status}`);
    error.status = response.status;
    throw error;
  }
  return body;
}

function showMessage(message, tone = "") {
  const element = $("#form-message");
  element.textContent = message;
  element.className = `notice ${tone}`.trim();
}

function setRequestControls({ pending, uncertain = false, committed = false }) {
  $("#submit-transfer").disabled = pending;
  $("#retry-transfer").hidden = !uncertain;
  $("#new-transfer").hidden = !committed && !uncertain;
  $("#replay-transfer").hidden = !committed;
  $("#approve-transfer").hidden = true;
  $("#source-account").disabled = pending;
  $("#destination-account").disabled = pending;
  $("#amount").disabled = pending;
}

function freezeForm() {
  const source = parseAccount($("#source-account").value);
  const destination = parseAccount($("#destination-account").value);
  const amount = parsePaise($("#amount").value);
  if (source === destination) throw new Error("Choose two different accounts.");
  const mandateID = $("#mandate-select").value;
  const body = { lines: [{ account_id: source, amount: -amount }, { account_id: destination, amount }] };
  if (mandateID) body.mandate_id = mandateID;
  return {
    key: `web:${crypto.randomUUID()}`,
    body,
  };
}

function needsStepUp(request) {
  const id = request.body?.mandate_id;
  if (!id) return false;
  const policy = state.mandates.find((mandate) => mandate.id === id);
  const threshold = policy?.confirm_above_paise;
  const amount = BigInt(request.body.lines.find((line) => line.amount > 0)?.amount || 0);
  return threshold !== undefined && threshold !== null && amount > BigInt(threshold);
}

function savePending(request) {
  sessionStorage.setItem(savedRequestKey, JSON.stringify(request));
  $("#idempotency-key").value = request.key;
}

function readPending() {
  try {
    const request = JSON.parse(sessionStorage.getItem(savedRequestKey) || "null");
    return request && typeof request.key === "string" && request.body ? request : null;
  } catch {
    return null;
  }
}

async function sendTransfer(request) {
  setRequestControls({ pending: true });
  showMessage("Sending transfer to the ledger…");
  try {
    const response = await api("/transfers", {
      method: "POST",
      headers: { "Content-Type": "application/json", "Idempotency-Key": request.key },
      body: JSON.stringify(request.body),
    });
    const transfer = { ...request, id: response.transfer_id, amount: request.body.lines.find((line) => line.amount > 0).amount };
    sessionStorage.removeItem(savedRequestKey);
    localStorage.setItem(lastTransferKey, transfer.id);
    setRequestControls({ pending: false, committed: true });
    $("#approve-transfer").hidden = true;
    showMessage(`Committed as ${transfer.id}. Retrying this request returns the same transfer.`, "success");
    // The write is already committed. A read-side outage must not turn it into an
    // apparent uncertain write or hide the known transfer from the detail panel.
    void Promise.allSettled([refreshSummary(), refreshTransfers(), ...(request.body.mandate_id ? [refreshMandates()] : [])]);
    await selectTransfer(transfer.id, transfer);
  } catch (error) {
    if (error.status === 403 && !request.body.confirmation_id && needsStepUp(request)) {
      setRequestControls({ pending: false });
      $("#approve-transfer").hidden = false;
      showMessage(`Step-up approval is required. ${error.message} The exact transfer is saved and will keep its idempotency key.`, "warning");
      return;
    }
    const isCertainRejection = Number.isInteger(error.status) && error.status >= 400 && error.status < 500;
    if (isCertainRejection) {
      sessionStorage.removeItem(savedRequestKey);
      setRequestControls({ pending: false });
      showMessage(`Transfer rejected. ${error.message}`, "error");
    } else {
      setRequestControls({ pending: false, uncertain: true });
      showMessage(`${error.message} Retry uses the saved request and the same idempotency key.`, "warning");
    }
  }
}

async function refreshSummary() {
  try {
    const summary = await api("/v1/summary");
    $("#metric-accounts").textContent = Number(summary.accounts).toLocaleString("en-IN");
    $("#metric-customer").textContent = formatRupees(summary.customer_paise);
    $("#metric-drift").textContent = `${summary.drift_paise === 0 ? "0" : formatRupees(summary.drift_paise)}${summary.drift_paise === 0 ? " · clean" : ""}`;
    $("#metric-drift").className = summary.drift_paise === 0 ? "metric-good" : "metric-bad";
    $("#metric-inbox").textContent = Number(summary.inbox_events).toLocaleString("en-IN");
    $("#metric-pending").textContent = `${summary.outbox_pending} pending`;
    const source = parseAccount($("#source-account").value);
    const destination = parseAccount($("#destination-account").value);
    await Promise.all([setAccountBalance(source, "#source-balance"), setAccountBalance(destination, "#destination-balance")]);
  } catch (error) {
    $("#metric-drift").textContent = "Unavailable";
    $("#metric-drift").className = "metric-bad";
  }
}

async function setAccountBalance(id, selector) {
  const account = await api(`/v1/accounts/${id}`);
  $(selector).textContent = formatRupees(account.balance_paise);
}

async function refreshTransfers() {
  const body = await api("/v1/transfers?limit=20");
  const tbody = $("#transfer-rows");
  tbody.replaceChildren();
  if (!body.items.length) {
    tbody.innerHTML = '<tr><td colspan="3" class="empty">No transfers yet. Send a payment to begin.</td></tr>';
    return;
  }
  for (const transfer of body.items) {
    const row = document.createElement("tr");
    const button = document.createElement("button");
    button.className = "transfer-link";
    button.type = "button";
    button.textContent = `${transfer.transfer_id.slice(0, 8)}…`;
    button.addEventListener("click", () => {
      setWorkspaceView("payments");
      void selectTransfer(transfer.transfer_id);
    });
    const idCell = document.createElement("td");
    idCell.append(button);
    const dateCell = document.createElement("td");
    dateCell.textContent = new Date(transfer.created_at).toLocaleString();
    const statusCell = document.createElement("td");
    statusCell.textContent = transfer.status;
    row.append(idCell, dateCell, statusCell);
    tbody.append(row);
  }
}

function setStage(name, complete, label) {
  const element = $(`#stage-${name}`);
  element.classList.toggle("complete", complete);
  element.querySelector(".stage-state").textContent = complete ? "Complete" : label;
}

async function selectTransfer(id, knownTransfer = null) {
  clearTimeout(state.pollTimer);
  state.transfer = { id, knownTransfer };
  state.afterID = "0";
  state.journalTotal = 0n;
  $("#selected-title").textContent = "Transfer detail";
  $("#selected-id").hidden = false;
  $("#selected-id").textContent = id;
  $("#detail-status").hidden = false;
  $("#detail-status").textContent = knownTransfer ? "Committed" : "Loading";
  $("#detail-status").className = `status-pill ${knownTransfer ? "done" : ""}`;
  $("#empty-detail").hidden = true;
  $("#transfer-detail").hidden = false;
  $("#replay-transfer").hidden = !knownTransfer;
  $("#journal-rows").innerHTML = '<tr><td colspan="3" class="empty">Loading journal…</td></tr>';
  $("#conflict-demo").disabled = !knownTransfer;
  if (knownTransfer) {
    $("#conflict-demo").dataset.amount = String(knownTransfer.amount);
    $("#conflict-demo").dataset.key = knownTransfer.key;
    $("#conflict-demo").dataset.source = String(knownTransfer.body.lines[0].account_id);
    $("#conflict-demo").dataset.destination = String(knownTransfer.body.lines[1].account_id);
  }
  try {
    await Promise.all([loadJournal(id, true), refreshDelivery(id)]);
    state.pollDeadline = Date.now() + 20_000;
    schedulePoll();
  } catch (error) {
    $("#delivery-message").textContent = error.message;
    $("#delivery-message").className = "notice warning";
    state.pollDeadline = Date.now() + 20_000;
    schedulePoll();
  }
}

async function loadJournal(id, reset) {
  const query = new URLSearchParams({ limit: "20" });
  if (!reset && state.afterID !== "0") query.set("after_id", state.afterID);
  const page = await api(`/v1/transfers/${id}/lines?${query}`);
  if (!state.transfer || state.transfer.id !== id) return;
  if (reset) $("#journal-rows").replaceChildren();
  for (const line of page.items) {
    const amount = BigInt(line.amount_paise);
    state.journalTotal += amount;
    const row = document.createElement("tr");
    row.className = "journal-table";
    const account = document.createElement("td");
    account.textContent = line.account_id;
    const direction = document.createElement("td");
    direction.textContent = amount < 0n ? "Debit" : "Credit";
    direction.className = amount < 0n ? "debit" : "credit";
    const value = document.createElement("td");
    value.textContent = formatRupees(amount);
    value.className = amount < 0n ? "debit" : "credit";
    row.append(account, direction, value);
    $("#journal-rows").append(row);
  }
  if (reset && page.items.length === 0) {
    $("#journal-rows").innerHTML = '<tr><td colspan="3" class="empty">This transfer has no journal lines.</td></tr>';
  }
  state.afterID = page.next_after_id || "0";
  $("#load-more-lines").hidden = !page.next_after_id;
  $("#journal-total").textContent = formatRupees(state.journalTotal);
  $("#journal-sum").textContent = `${page.next_after_id ? "Partial page" : "All lines"}`;
  $("#journal-integrity").textContent = state.afterID === "0" && state.journalTotal === 0n ? "Balanced · total is zero paise" : state.afterID !== "0" ? "Load remaining pages to check total." : "Journal does not sum to zero.";
}

async function refreshDelivery(id) {
  const status = await api(`/v1/transfers/${id}`);
  if (!state.transfer || state.transfer.id !== id) return false;
  const committed = status.status === "committed";
  const published = status.published_events > 0;
  const consumed = status.consumed_events > 0;
  setStage("commit", committed, "Waiting");
  setStage("publish", published, "Waiting");
  setStage("consume", consumed, "Waiting");
  $("#detail-status").textContent = consumed ? "Delivered" : published ? "Published" : committed ? "Committed" : status.status;
  $("#detail-status").className = `status-pill ${consumed ? "done" : ""}`;
  $("#delivery-message").textContent = status.outbox_events === 0
    ? "This is the opening ledger transfer. It has no associated event."
    : consumed
      ? "The event is durably stored in the consumer inbox."
      : published
        ? "The broker acknowledged the event. The consumer is processing it."
        : "The transfer is committed. Waiting for the outbox relay.";
  $("#delivery-message").className = `notice ${committed ? "success" : ""}`;
  return consumed || status.outbox_events === 0;
}

function schedulePoll() {
  if (!state.transfer || Date.now() >= state.pollDeadline) {
    $("#delivery-message").textContent += " You can refresh the status to check again.";
    return;
  }
  state.pollTimer = setTimeout(async () => {
    const selected = state.transfer;
    try {
      const done = await refreshDelivery(selected.id);
      if (!done && state.transfer === selected) schedulePoll();
    } catch {
      if (state.transfer === selected) schedulePoll();
    }
  }, 1000);
}

function setWorkspaceView(view) {
  const normalized = ["payments", "activity", "mandates", "accounts"].includes(view) ? view : "payments";
  $("#payments-view").hidden = normalized !== "payments";
  $("#activity-view").hidden = normalized !== "activity";
  $("#mandates-view").hidden = normalized !== "mandates";
  $("#accounts-view").hidden = normalized !== "accounts";
  document.querySelectorAll("[data-view]").forEach((link) => {
    const active = link.dataset.view === normalized;
    link.classList.toggle("active", active);
    if (active) link.setAttribute("aria-current", "page");
    else link.removeAttribute("aria-current");
  });
  const crumbs = {
    payments: 'Payments <span class="crumb">/</span> Ledger',
    activity: 'Activity <span class="crumb">/</span> Recent transfers',
    mandates: 'Mandates <span class="crumb">/</span> Spending policies',
    accounts: 'Accounts <span class="crumb">/</span> Directory &amp; Audit',
  };
  $(".topbar > span").innerHTML = crumbs[normalized];
  if (normalized === "mandates") void refreshMandates();
  if (normalized === "activity") void refreshTransfers();
  if (normalized === "accounts") void refreshAuditLogs();
}

async function refreshAuditLogs() {
  const tbody = $("#audit-rows");
  if (!tbody) return;
  try {
    const data = await api("/v1/audit-logs");
    const items = data.items || [];
    tbody.replaceChildren();
    if (!items.length) {
      const tr = document.createElement("tr");
      const td = appendText(tr, "td", "No audit events recorded yet.", "empty");
      td.colSpan = 4;
      tbody.append(tr);
      return;
    }
    items.forEach((entry) => {
      const tr = document.createElement("tr");
      appendText(tr, "td", formatTime(entry.created_at));
      appendText(tr, "td", entry.actor || "anonymous");
      appendText(tr, "td", entry.action || "—");
      appendText(tr, "td", `${entry.resource_type}:${entry.resource_id}`);
      tbody.append(tr);
    });
  } catch (err) {
    tbody.replaceChildren();
    const tr = document.createElement("tr");
    const td = appendText(tr, "td", `Could not load audit logs: ${err.message}`, "empty");
    td.colSpan = 4;
    tbody.append(tr);
  }
}

function appendText(parent, tag, text, className = "") {
  const node = document.createElement(tag);
  node.textContent = text;
  if (className) node.className = className;
  parent.append(node);
  return node;
}

function formatInputRupees(paise) {
  const amount = BigInt(String(paise));
  return `${amount / 100n}.${String(amount % 100n).padStart(2, "0")}`;
}

function renderMandates() {
  const list = $("#mandate-list");
  const select = $("#mandate-select");
  const selected = select.value;
  list.replaceChildren();
  const active = state.mandates.filter((item) => item.status === "active");
  select.replaceChildren(new Option("No mandate · direct transfer", ""));
  for (const item of active) {
    const option = new Option(`Payer ${item.payer_account_id} · ${formatRupees(item.per_tx_limit_paise)} / payment · ${item.id.slice(0, 8)}`, item.id);
    select.add(option);
  }
  if (active.some((item) => item.id === selected)) select.value = selected;
  if (state.mandates.length === 0) {
    appendText(list, "p", "No mandates yet. Create a principal, preview an instruction and issue the first mandate.", "empty");
    return;
  }
  for (const policy of state.mandates) {
    const card = document.createElement("article");
    card.className = `mandate-card ${policy.status === "revoked" ? "revoked" : ""}`;
    const header = document.createElement("div");
    header.className = "mandate-card-heading";
    appendText(header, "strong", policy.intent_text || "Spending policy");
    appendText(header, "span", policy.status, `status-pill ${policy.status === "active" ? "done" : ""}`);
    card.append(header);
    appendText(card, "code", policy.id);
    const spent = BigInt(String(policy.spent_paise));
    const cap = BigInt(String(policy.cumulative_limit_paise));
    const facts = document.createElement("dl");
    for (const [label, value] of [
      ["Payer", `Account ${policy.payer_account_id}`],
      ["Allowed payees", policy.allowed_payees?.length ? policy.allowed_payees.map((id) => `Account ${id}`).join(", ") : "Any account"],
      ["Per payment", formatRupees(policy.per_tx_limit_paise)],
      ["Remaining budget", formatRupees(cap - spent)],
      ["Expires", new Date(policy.valid_until).toLocaleString()],
      ["Step-up above", policy.confirm_above_paise == null ? "Not configured" : formatRupees(policy.confirm_above_paise)],
    ]) {
      const pair = document.createElement("div");
      appendText(pair, "dt", label);
      appendText(pair, "dd", value);
      facts.append(pair);
    }
    card.append(facts);
    const actions = document.createElement("div");
    actions.className = "mandate-card-actions";
    const use = document.createElement("button");
    use.type = "button";
    use.className = "button secondary";
    use.textContent = "Use for a transfer";
    use.addEventListener("click", () => {
      $("#mandate-select").value = policy.id;
      $("#source-account").value = String(policy.payer_account_id);
      if (policy.allowed_payees?.length) $("#destination-account").value = String(policy.allowed_payees[0]);
      $("#amount").value = formatInputRupees(policy.per_tx_limit_paise);
      setWorkspaceView("payments");
      $("#payments").scrollIntoView({ behavior: "smooth" });
    });
    actions.append(use);
    if (policy.status === "active") {
      const revoke = document.createElement("button");
      revoke.type = "button";
      revoke.className = "text-button danger-text";
      revoke.textContent = "Revoke mandate";
      revoke.addEventListener("click", async () => {
        if (!window.confirm("Revoke this mandate? Future transfers using it will be denied.")) return;
        try {
          await api(`/v1/mandates/${policy.id}/revoke`, { method: "POST" });
          $("#mandate-message").textContent = "Mandate revoked. The register now reflects the API state.";
          await refreshMandates();
        } catch (error) {
          $("#mandate-message").textContent = error.message;
        }
      });
      actions.append(revoke);
    }
    card.append(actions);
    list.append(card);
  }
}

async function refreshMandates() {
  try {
    state.mandates = await api("/v1/mandates");
    renderMandates();
  } catch (error) {
    $("#mandate-list").replaceChildren();
    appendText($("#mandate-list"), "p", `Could not load mandates: ${error.message}`, "notice error");
  }
}

$("#principal-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  try {
    const principal = await api("/v1/principals", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ kind: $("#principal-kind").value, name: $("#principal-name").value.trim() }),
    });
    state.principal = principal;
    $("#principal-result").textContent = `Principal #${principal.id} · ${principal.kind} · ${principal.name}`;
    $("#principal-message").textContent = "Principal created. Preview or issue an instruction for this identity.";
    $("#issue-mandate").disabled = !state.mandatePreview;
  } catch (error) {
    $("#principal-message").textContent = error.message;
  }
});

$("#mandate-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  state.mandatePreview = null;
  $("#issue-mandate").disabled = true;
  try {
    const preview = await api("/v1/mandates/compile", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        text: $("#mandate-instruction").value.trim(),
        principal_id: state.principal?.id || 0,
        kind: "intent",
        materialize: false,
      }),
    });
    state.mandatePreview = preview;
    $("#mandate-preview").hidden = false;
    $("#mandate-preview").textContent = JSON.stringify(preview, null, 2);
    $("#mandate-message").textContent = `Preview valid: payer ${preview.PayerAccountID}, ${formatRupees(preview.PerTxLimitPaise)} per payment, ${formatRupees(preview.CumulativeLimitPaise)} total, payees ${(preview.AllowedPayees || []).join(", ")}.`;
    $("#issue-mandate").disabled = !state.principal;
  } catch (error) {
    $("#mandate-preview").hidden = true;
    $("#mandate-message").textContent = `Instruction not supported: ${error.message}`;
  }
});

$("#mandate-instruction").addEventListener("input", () => {
  state.mandatePreview = null;
  $("#mandate-preview").hidden = true;
  $("#issue-mandate").disabled = true;
});

$("#issue-mandate").addEventListener("click", async () => {
  if (!state.principal || !state.mandatePreview) return;
  const button = $("#issue-mandate");
  button.disabled = true;
  try {
    const policy = await api("/v1/mandates/compile", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        text: $("#mandate-instruction").value.trim(),
        principal_id: state.principal.id,
        kind: "intent",
        materialize: true,
      }),
    });
    $("#mandate-message").textContent = `Mandate ${policy.id} issued and signed by the local demo service.`;
    await refreshMandates();
  } catch (error) {
    $("#mandate-message").textContent = `Could not issue mandate: ${error.message}`;
    button.disabled = false;
  }
});

document.querySelectorAll("[data-view]").forEach((button) => {
  button.addEventListener("click", () => setWorkspaceView(button.dataset.view));
});
$("#refresh-audit")?.addEventListener("click", () => void refreshAuditLogs());

$("#preset-direct")?.addEventListener("click", () => {
  setWorkspaceView("payments");
  $("#source-account").value = "1";
  $("#destination-account").value = "2";
  $("#amount").value = "10.00";
  $("#mandate-select").value = "";
  void refreshAccountBalances();
  showMessage("Ready: click Send payment to commit ₹10.00 and watch all 3 delivery stages.", "info");
});

$("#preset-mandates-tab")?.addEventListener("click", () => setWorkspaceView("mandates"));

$("#preset-cap")?.addEventListener("click", () => {
  $("#mandate-instruction").value = "payer 1, 50 rupees per payment, total 80, payee 42, for 7 days";
  $("#preview-mandate").click();
});

$("#preset-stepup")?.addEventListener("click", () => {
  $("#mandate-instruction").value = "payer 2, 100 rupees per payment, total 100, payee 42, confirm above 10, for 7 days";
  $("#preview-mandate").click();
});

$("#preset-x402")?.addEventListener("click", async () => {
  const box = $("#x402-result");
  const mandateID = $("#mandate-select").value;
  const payerID = Number.parseInt($("#source-account").value.trim() || "1", 10) || 1;
  if (!box) return;
  box.hidden = false;
  if (!mandateID) {
    box.textContent = "Calling GET /v1/metered/search without a mandate (x402 quote)...";
    try {
      const res = await fetch("/v1/metered/search");
      const data = await res.json();
      box.textContent = `HTTP ${res.status} Payment Required (x402 Quote)\n` + JSON.stringify(data, null, 2) +
        "\n\nTip: Issue a mandate for payee 10000 in Mandates, select it in Spending mandate, and click this again to settle ₹1.00!";
    } catch (err) {
      box.textContent = `x402 quote failed: ${err.message}`;
    }
    return;
  }
  box.textContent = "Settling ₹1.00 x402 metered search via mandate...";
  try {
    const data = await api("/v1/metered/search", {
      method: "POST",
      headers: { "Idempotency-Key": crypto.randomUUID() },
      body: JSON.stringify({ mandate_id: mandateID, payer_account_id: payerID, query: "agentic ledger" }),
    });
    box.textContent = "HTTP 200 OK · x402 Settled Atomically\n" + JSON.stringify(data, null, 2);
    if (data.settlement?.transfer_id) {
      await selectTransfer(data.settlement.transfer_id, data.settlement);
    }
    await Promise.all([refreshSummary(), refreshAccountBalances()]);
  } catch (err) {
    box.textContent = `x402 settlement rejected: ${err.message}`;
  }
});

$("#transfer-form").addEventListener("submit", (event) => {
  event.preventDefault();
  try {
    const request = freezeForm();
    savePending(request);
    void sendTransfer(request);
  } catch (error) {
    showMessage(error.message, "error");
  }
});

$("#retry-transfer").addEventListener("click", () => {
  const request = readPending();
  if (request) void sendTransfer(request);
});

$("#approve-transfer").addEventListener("click", async () => {
  const request = readPending();
  if (!request?.body?.mandate_id) return;
  const button = $("#approve-transfer");
  button.disabled = true;
  try {
    const approval = await api(`/v1/mandates/${request.body.mandate_id}/confirm`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(request.body),
    });
    request.body.confirmation_id = approval.confirmation_id;
    savePending(request);
    showMessage("Local demo approval recorded for this exact transfer. Submitting it now…", "warning");
    await sendTransfer(request);
  } catch (error) {
    showMessage(`Could not obtain approval: ${error.message}`, "error");
  } finally {
    button.disabled = false;
  }
});

$("#replay-transfer").addEventListener("click", async () => {
  const transfer = state.transfer?.knownTransfer;
  if (!transfer) return;
  const button = $("#replay-transfer");
  button.disabled = true;
  try {
    const result = await api("/transfers", {
      method: "POST",
      headers: { "Content-Type": "application/json", "Idempotency-Key": transfer.key },
      body: JSON.stringify(transfer.body),
    });
    if (result.transfer_id !== transfer.id) throw new Error("Replay returned a different transfer ID.");
    showMessage(`Replay returned the same transfer ${result.transfer_id}; no second journal was written.`, "success");
    await Promise.allSettled([refreshSummary(), refreshTransfers(), refreshMandates()]);
  } catch (error) {
    showMessage(`Replay could not be verified: ${error.message}`, "error");
  } finally {
    button.disabled = false;
  }
});

$("#new-transfer").addEventListener("click", () => {
  sessionStorage.removeItem(savedRequestKey);
  $("#idempotency-key").value = "Created when sent";
  setRequestControls({ pending: false });
  showMessage("Ready for a new transfer. A fresh idempotency key will be created when sent.");
});

$("#conflict-demo").addEventListener("click", async (event) => {
  const button = event.currentTarget;
  const changedAmount = Number(button.dataset.amount) + 1;
  try {
    await api("/transfers", {
      method: "POST",
      headers: { "Content-Type": "application/json", "Idempotency-Key": button.dataset.key },
      body: JSON.stringify({ lines: [
        { account_id: Number(button.dataset.source), amount: -changedAmount },
        { account_id: Number(button.dataset.destination), amount: changedAmount },
      ] }),
    });
    $("#delivery-message").textContent = "Unexpected response. The changed request was accepted.";
    $("#delivery-message").className = "notice error";
  } catch (error) {
    $("#delivery-message").textContent = error.status === 422
      ? "HTTP 422 confirmed. This key is already bound to the original request body."
      : error.message;
    $("#delivery-message").className = error.status === 422 ? "notice success" : "notice error";
  }
});

$("#load-more-lines").addEventListener("click", async () => {
  if (!state.transfer) return;
  try {
    await loadJournal(state.transfer.id, false);
  } catch (error) {
    $("#delivery-message").textContent = error.message;
    $("#delivery-message").className = "notice error";
  }
});

$("#refresh-status").addEventListener("click", async () => {
  if (!state.transfer) return;
  const id = state.transfer.id;
  try {
    const done = await refreshDelivery(id);
    clearTimeout(state.pollTimer);
    state.pollDeadline = Date.now() + 20_000;
    if (!done) schedulePoll();
  } catch (error) {
    if (state.transfer?.id === id) {
      $("#delivery-message").textContent = `${error.message} The committed transfer remains available; retry the status read.`;
      $("#delivery-message").className = "notice warning";
    }
  }
});

$("#refresh-transfers").addEventListener("click", () => void refreshTransfers().catch((error) => {
  $("#form-message").textContent = error.message;
}));
$("#refresh-all").addEventListener("click", () => void Promise.all([refreshSummary(), refreshTransfers()]));
$("#refresh-mandates").addEventListener("click", () => void refreshMandates());

$("#mandate-select").addEventListener("change", () => {
  const policy = state.mandates.find((item) => item.id === $("#mandate-select").value);
  if (!policy) return;
  $("#source-account").value = String(policy.payer_account_id);
  if (policy.allowed_payees?.length) $("#destination-account").value = String(policy.allowed_payees[0]);
  $("#amount").value = formatInputRupees(policy.per_tx_limit_paise);
  void refreshSummary();
});

$("#account-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  try {
    const id = parseAccount($("#lookup-account").value);
    const account = await api(`/v1/accounts/${id}`);
    $("#lookup-result").textContent = `Account ${account.id} · ${formatRupees(account.balance_paise)} · overdraft ${formatRupees(account.overdraft_paise)}`;
  } catch (error) {
    $("#lookup-result").textContent = error.message;
  }
});

async function start() {
  const pending = readPending();
  if (pending) {
    $("#idempotency-key").value = pending.key;
    setRequestControls({ pending: false, uncertain: true });
    showMessage("An earlier request may have reached the server. Retry it safely with the saved key.", "warning");
  } else {
    $("#idempotency-key").value = "Created when sent";
  }
  const lastID = localStorage.getItem(lastTransferKey);
  const results = await Promise.allSettled([refreshSummary(), refreshTransfers(), refreshMandates()]);
  const activityError = results.find((result) => result.status === "rejected");
  if (activityError) showMessage(activityError.reason.message, "error");
  if (lastID) await selectTransfer(lastID).catch((error) => {
    $("#delivery-message").textContent = error.message;
  });
}

void start();
