const EMPTY_QUEUE = Object.freeze({ items: [], paused: false });

// A queued message can be handed to the running turn (N41): `delivery` is "sending" while that request is out
// and "delivered" once the gateway wrote it to the turn's process. Such a message stays in the queue (it is not
// removed until the model starts on it, which the transcript shows) and cannot be removed by hand: the process
// already has it. When the turn ends it goes back to being an ordinary queued message.
function withoutDelivery(item) {
  if (!item.delivery) return item;
  const { delivery: _delivery, ...rest } = item;
  return rest;
}

export function messageQueueReducer(state, action) {
  if (action.type === "enqueue") {
    if (state.items.some((item) => item.id === action.message.id)) return state;
    return { ...state, items: [...state.items, action.message] };
  }
  if (action.type === "restore") {
    if (state.items.some((item) => item.id === action.message.id)) return state;
    return { ...state, items: [withoutDelivery(action.message), ...state.items] };
  }
  if (action.type === "remove") {
    const items = state.items.filter((item) => item.id !== action.id);
    return items.length ? { ...state, items } : EMPTY_QUEUE;
  }
  if (action.type === "deliver") {
    if (!state.items.some((item) => item.id === action.id && item.delivery !== action.delivery)) return state;
    return { ...state, items: state.items.map((item) => item.id === action.id ? { ...item, delivery: action.delivery } : item) };
  }
  if (action.type === "undeliver") {
    const ids = action.ids ? new Set(action.ids) : null;
    if (!state.items.some((item) => item.delivery && (!ids || ids.has(item.id)))) return state;
    return { ...state, items: state.items.map((item) => !ids || ids.has(item.id) ? withoutDelivery(item) : item) };
  }
  if (action.type === "pause") return state.items.length ? { ...state, paused: true } : EMPTY_QUEUE;
  return state.items.length ? { ...state, paused: false } : EMPTY_QUEUE;
}

// The next message to hand to the running turn, or null. Order is kept: only the first message not handed over
// yet, and only once every message before it was accepted; one with attachments or skills never joins a running
// turn (it waits for a turn of its own, and so does everything behind it). A paused queue hands nothing over.
export function midTurnCandidate(state) {
  if (state.paused) return null;
  for (const item of state.items) {
    if (item.delivery === "delivered") continue;
    if (item.delivery === "sending") return null;
    if (item.attachments?.length || item.skill_ids?.length || !item.text.trim()) return null;
    return item;
  }
  return null;
}

// Whether the head of the queue is handed to the running turn: it must not also be sent as a turn of its own.
export function queueHeadDelivered(state) {
  return Boolean(state.items[0]?.delivery);
}
