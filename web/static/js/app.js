const $ = (selector) => document.querySelector(selector);

const toast = (message, type = 'info') => window.Alpine?.store('toasts').show(message, type);

const refreshLists = () => {
    htmx.trigger(document.body, 'taskUpdated');
    htmx.trigger(document.body, 'historyUpdated');
};

document.addEventListener('alpine:init', () => {
    Alpine.store('toasts', {
        items: [],
        icons: { success: '✓', error: '✕', warning: '!', info: 'i' },
        show(message, type = 'info', duration = 4000) {
            if (!message) return;
            const id = crypto.randomUUID();
            this.items.push({ id, message, type, hiding: false });
            if (duration > 0) setTimeout(() => this.hide(id), duration);
        },
        hide(id) {
            const item = this.items.find((t) => t.id === id);
            if (!item) return;
            item.hiding = true;
            setTimeout(() => { this.items = this.items.filter((t) => t.id !== id); }, 250);
        },
    });

    Alpine.store('runs', {
        items: {},
        connected: false,
        get list() { return Object.values(this.items); },
        forTask(taskId) { return this.list.find((run) => run.task_id === taskId); },
        start({ id, task_id, task_name }) {
            this.items[id] ??= { id, task_id, task_name, bars: {}, file: '' };
        },
        async cancel(id) {
            const res = await fetch(`/api/v1/executions/${id}/cancel`, { method: 'POST' });
            if (res.ok) toast('Cancelling execution', 'success');
            else toast(errorMessage(await res.text(), res.status), 'error');
        },
    });
});

// ── htmx ──────────────────────────────────────────────────────────────────

function errorMessage(text, status) {
    try {
        const message = JSON.parse(text)?.error?.message;
        if (message) return message;
    } catch {
        // Plain-text error body.
    }
    return text?.trim().slice(0, 200) || `Request failed (HTTP ${status})`;
}

document.addEventListener('htmx:response:error', (event) => {
    const { ctx } = event.detail;
    toast(errorMessage(ctx.text, ctx.response.status), 'error');
});

document.addEventListener('htmx:error', (event) => {
    toast(`Request failed: ${event.detail.error?.message ?? 'network error'}`, 'error');
});

// Server responses fire these through the HX-Trigger header.
document.addEventListener('toast', (event) => toast(event.detail.message, event.detail.type));
document.addEventListener('closeModal', () => $('#modal')?.close());

let inflight = 0;
document.addEventListener('htmx:before:request', (event) => {
    event.detail.ctx.countedInflight = true;
    $('#htmx-indicator')?.classList.toggle('active', ++inflight > 0);
});
document.addEventListener('htmx:finally:request', (event) => {
    // finally fires for requests a declined hx-confirm stopped before they started.
    if (!event.detail.ctx.countedInflight) return;
    $('#htmx-indicator')?.classList.toggle('active', --inflight > 0);
});

// Content swapped into a closed <dialog> opens it.
document.addEventListener('htmx:after:swap', (event) => {
    const dialog = event.detail.ctx.target?.closest?.('dialog');
    if (dialog && !dialog.open) dialog.showModal();
});

// ── Dialogs and pickers ───────────────────────────────────────────────────

document.addEventListener('click', (event) => {
    const close = event.target.closest('[data-close-modal]');
    if (close) {
        close.closest('dialog')?.close();
        return;
    }

    const pick = event.target.closest('[data-pick-path]');
    if (pick) {
        const input = $('#source-path');
        input.value = pick.dataset.pickPath;
        input.dispatchEvent(new Event('input', { bubbles: true }));
        pick.closest('dialog')?.close();
        return;
    }

    // A click on the backdrop lands on the dialog itself, outside its box.
    if (event.target instanceof HTMLDialogElement) {
        const r = event.target.getBoundingClientRect();
        const inside = event.clientX >= r.left && event.clientX <= r.right && event.clientY >= r.top && event.clientY <= r.bottom;
        if (!inside) event.target.close();
    }
});

// ── Live progress ─────────────────────────────────────────────────────────

const pending = new Map();
let flushScheduled = false;

// Progress can arrive once per archived file; apply at most once per frame.
function queueProgress(executionId, label, percent, file) {
    pending.set(`${executionId}\n${label}`, { executionId, label, percent, file });
    if (flushScheduled) return;
    flushScheduled = true;
    requestAnimationFrame(() => {
        flushScheduled = false;
        const runs = Alpine.store('runs');
        for (const { executionId, label, percent, file } of pending.values()) {
            const run = runs.items[executionId];
            if (!run) continue;
            if (label !== 'Archiving') delete run.bars.Archiving;
            run.bars[label] = percent;
            if (file !== undefined) run.file = file;
        }
        pending.clear();
    });
}

function handleProgress({ type, data = {} }) {
    const runs = Alpine.store('runs');
    switch (type) {
        case 'execution_started':
            runs.start({ id: data.execution_id, task_id: data.task_id, task_name: data.task_name });
            refreshLists();
            break;
        case 'archive_progress':
            queueProgress(data.execution_id, 'Archiving', data.progress_percent, data.current_file);
            break;
        case 'upload_progress':
            queueProgress(data.execution_id, `Uploading to ${data.backend_name}`, data.progress_percent, '');
            break;
        case 'sync_progress':
            queueProgress(data.execution_id, `Syncing to ${data.backend_name}`, data.progress_percent, data.current_file);
            break;
        case 'execution_completed':
        case 'execution_failed':
            delete runs.items[data.execution_id];
            refreshLists();
            break;
    }
}

// Live events only cover runs that start after connecting; seed the ones already running.
async function seedRunning() {
    try {
        const res = await fetch('/api/v1/executions?status=running');
        const { data = [] } = await res.json();
        const runs = Alpine.store('runs');
        runs.items = {};
        for (const e of data ?? []) runs.start({ id: e.id, task_id: e.task_id, task_name: e.task_name });
    } catch {
        // Seeding is best effort; live events still arrive.
    }
}

function connectProgress(delay = 1000) {
    const scheme = location.protocol === 'https:' ? 'wss' : 'ws';
    const ws = new WebSocket(`${scheme}://${location.host}/api/v1/ws/progress`);
    const runs = Alpine.store('runs');

    ws.onopen = () => {
        runs.connected = true;
        delay = 1000;
        seedRunning();
    };
    ws.onmessage = (event) => {
        try {
            handleProgress(JSON.parse(event.data));
        } catch (err) {
            console.error('bad progress event', err);
        }
    };
    ws.onclose = () => {
        runs.connected = false;
        setTimeout(() => connectProgress(Math.min(delay * 2, 30000)), delay);
    };
}

document.addEventListener('alpine:initialized', () => connectProgress());
