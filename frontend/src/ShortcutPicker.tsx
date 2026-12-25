import { useEffect, useRef, useState, type KeyboardEvent } from "react";
import { api } from "./api";
// Release the global binding before capturing and persist only after release.
let captureTransition: Promise<unknown> = Promise.resolve();
let captureResult: Promise<unknown> = Promise.resolve();
export const flushShortcutCapture = () => captureResult.then(() => {});
function changeCapture(action: () => Promise<void>): Promise<void> {
  const next = captureTransition.then(action, action);
  captureResult = next;
  captureTransition = next.catch(() => {});
  return next;
}
export function shortcutFromKey(
  event: Pick<
    KeyboardEvent,
    "key" | "ctrlKey" | "altKey" | "shiftKey" | "metaKey"
  >,
): string | null {
  if (
    [
      "Control",
      "Alt",
      "Shift",
      "Meta",
      "Escape",
      "Dead",
      "Unidentified",
    ].includes(event.key)
  )
    return null;
  const names: Record<string, string> = {
    " ": "Space",
    ArrowUp: "Up",
    ArrowDown: "Down",
    ArrowLeft: "Left",
    ArrowRight: "Right",
    "+": "Plus",
  };
  const key =
    names[event.key] ??
    (event.key.length === 1 ? event.key.toUpperCase() : event.key);
  return [
    ...(event.ctrlKey ? ["Ctrl"] : []),
    ...(event.altKey ? ["Alt"] : []),
    ...(event.shiftKey ? ["Shift"] : []),
    ...(event.metaKey ? ["Super"] : []),
    key,
  ].join("+");
}
export function ShortcutPicker({
  name,
  value,
  autoEdit = false,
  onChange,
  onCancel,
  onRemove,
  onError,
}: {
  name: string;
  value: string;
  autoEdit?: boolean;
  onChange: (value: string) => Promise<void>;
  onCancel?: () => void;
  onRemove?: () => void;
  onError: (message: string) => void;
}) {
  const [editing, setEditing] = useState(false);
  const [ready, setReady] = useState(false);
  const [pending, setPending] = useState<string | null>(null);
  const active = useRef(false);
  const draft = useRef<string | null>(null);
  const change = useRef(onChange);
  change.current = onChange;
  const cancel = useRef(onCancel);
  cancel.current = onCancel;
  const begin = () => {
    if (active.current) return;
    active.current = true;
    draft.current = null;
    setPending(null);
    setEditing(true);
    setReady(false);
    void changeCapture(api.beginShortcutCapture)
      .then(() => {
        if (active.current) setReady(true);
      })
      .catch((error) => {
        active.current = false;
        setEditing(false);
        onError(String(error));
      });
  };
  const finish = (next: string | null) => {
    if (!active.current) return;
    active.current = false;
    setEditing(false);
    setReady(false);
    const save = next !== null && next !== value ? next : null;
    if (save === null) {
      void changeCapture(async () => {
        await api.endShortcutCapture();
        cancel.current?.();
      }).catch((error) => onError(String(error)));
      return;
    }
    void changeCapture(async () => {
      await api.endShortcutCapture();
      await change.current(save);
    }).catch((error) => onError(String(error)));
  };
  useEffect(() => {
    if (autoEdit) begin();
    return () => {
      if (active.current) {
        active.current = false;
        const next = draft.current;
        void changeCapture(async () => {
          await api.endShortcutCapture();
          if (next !== null) await change.current(next);
        }).catch((error) => onError(String(error)));
      }
    };
  }, []);
  useEffect(() => {
    const close = () => finish(draft.current);
    window.addEventListener("voice-type-cancel-capture", close);
    return () => window.removeEventListener("voice-type-cancel-capture", close);
  }, []);
  return (
    <div className="shortcut-row">
      <div className="shortcut-description">
        <span>{name}</span>
      </div>
      <div className="shortcut-control">
        <button
          className="shortcut-key"
          aria-label={`Change ${name.toLowerCase()} shortcut`}
          aria-pressed={editing}
          onClick={begin}
          onBlur={() => finish(draft.current)}
          onKeyDown={(event) => {
            if (!active.current) return;
            if (event.key === "Tab") {
              finish(draft.current);
              return;
            }
            event.preventDefault();
            event.stopPropagation();
            if (event.key === "Escape") {
              finish(null);
              return;
            }
            if (!ready || event.repeat) return;
            if (event.key === "Enter" && draft.current !== null) {
              finish(draft.current);
              return;
            }
            const shortcut = shortcutFromKey(event);
            if (shortcut) {
              draft.current = shortcut;
              setPending(shortcut);
            }
          }}
        >
          {(editing ? pending : value)
            ? (editing ? pending! : value).split("+").map((key, index) => (
                <span className="key-part" key={`${key}-${index}`}>
                  {index > 0 && (
                    <span className="key-plus" aria-hidden="true">
                      +
                    </span>
                  )}
                  <kbd>{key}</kbd>
                </span>
              ))
            : editing
              ? ready
                ? "Press keys…"
                : "Preparing…"
              : "Disabled"}
        </button>
        {!editing && onRemove && (
          <button
            className="text-button"
            aria-label={`Remove ${value} shortcut`}
            onClick={onRemove}
          >
            Remove
          </button>
        )}
      </div>
    </div>
  );
}
export function ShortcutList({
  value,
  onChange,
  onError,
}: {
  value: string[];
  onChange: (value: string[]) => Promise<void>;
  onError: (message: string) => void;
}) {
  const [adding, setAdding] = useState(false);
  const defaultShortcuts = value.length === 1 && value[0] === "Ctrl+Space";
  return (
    <div className="shortcut-list">
      {value.map((shortcut, index) => (
        <ShortcutPicker
          key={shortcut}
          name={index === 0 ? "Dictation" : `Dictation ${index + 1}`}
          value={shortcut}
          onChange={(next) =>
            onChange(value.map((item, i) => (i === index ? next : item)))
          }
          onRemove={() =>
            void flushShortcutCapture()
              .then(() => onChange(value.filter((_, i) => i !== index)))
              .catch((error) => onError(String(error)))
          }
          onError={onError}
        />
      ))}
      {adding && (
        <ShortcutPicker
          key="adding"
          name="New dictation"
          value=""
          autoEdit
          onChange={(shortcut) => {
            setAdding(false);
            return onChange([...value, shortcut]);
          }}
          onCancel={() => setAdding(false)}
          onError={onError}
        />
      )}
      <div className="shortcut-actions">
        {!adding && (
          <button className="text-button" onClick={() => setAdding(true)}>
            Add shortcut
          </button>
        )}
        {!defaultShortcuts && (
          <button
            className="text-button"
            onClick={() =>
              void flushShortcutCapture()
                .then(() => onChange(["Ctrl+Space"]))
                .catch((error) => onError(String(error)))
            }
          >
            Restore default
          </button>
        )}
      </div>
    </div>
  );
}
