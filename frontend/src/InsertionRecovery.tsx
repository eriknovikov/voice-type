import { useEffect, useId, useRef, useState } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { X } from "lucide-react";
import { api, type TranscriptRecovery } from "./api";

type Feedback = "copied" | "copyFailed" | "clearFailed";
type Interaction = {
  id?: number;
  dismissed?: boolean;
  viewing?: boolean;
  cleared?: boolean;
  pending?: "copy" | "clear";
  feedback?: Feedback;
};

export function useInsertionRecovery(
  recovery: TranscriptRecovery | undefined,
  available: boolean,
) {
  const id = recovery?.id;
  const [interaction, setInteraction] = useState<Interaction>({ id });
  // Reset before rendering a replacement. Never reopen private text after hide or disconnect.
  if (interaction.id !== id) setInteraction({ id });
  else if (!available && interaction.viewing)
    setInteraction({ ...interaction, viewing: false });

  const update = (patch: Partial<Interaction>) =>
    setInteraction((current) =>
      current.id === id ? { ...current, ...patch } : current,
    );
  const openView = () => update({ viewing: true, feedback: undefined });
  const copy = async (allowUncertain: boolean) => {
    if (!recovery || interaction.pending || interaction.cleared) return;
    if (recovery.uncertain && !allowUncertain) {
      openView();
      return;
    }
    update({ pending: "copy", feedback: undefined });
    try {
      await api.copyRecoveredTranscript(recovery.id, allowUncertain);
      update({ pending: undefined, feedback: "copied" });
    } catch {
      update({ pending: undefined, feedback: "copyFailed" });
    }
  };
  const clear = async () => {
    if (!recovery || interaction.pending || interaction.cleared) return;
    update({ viewing: false, pending: "clear", feedback: undefined });
    try {
      await api.clearRecoveredTranscript(recovery.id);
      update({ pending: undefined, cleared: true });
    } catch {
      update({ pending: undefined, feedback: "clearFailed" });
    }
  };

  if (!available || !recovery || interaction.cleared) return null;
  return {
    id: recovery.id,
    uncertain: recovery.uncertain,
    error: interaction.dismissed ? undefined : recovery.error,
    pending: interaction.pending,
    feedback: interaction.feedback,
    viewing: !!interaction.viewing,
    openView,
    closeView: () => update({ viewing: false }),
    dismiss: () => update({ dismissed: true }),
    copy,
    clear,
  };
}

type RecoveryControls = NonNullable<ReturnType<typeof useInsertionRecovery>>;

export function InsertionRecoveryBanner({
  recovery,
  onDiagnostics,
}: {
  recovery: RecoveryControls;
  onDiagnostics: () => void;
}) {
  return (
    <div
      className="alert error recovery-banner"
      role="alert"
      aria-label="Insertion recovery"
    >
      <span className="feedback-text" tabIndex={0}>
        {recovery.error}
      </span>
      <span className="alert-actions">
        <button
          className="text-button"
          disabled={!!recovery.pending}
          onClick={() => void recovery.copy(false)}
        >
          Copy transcript
        </button>
        <button className="text-button" onClick={onDiagnostics}>
          Diagnostics
        </button>
        <button
          className="icon-button"
          aria-label="Dismiss insertion error"
          onClick={recovery.dismiss}
        >
          <X size={15} aria-hidden="true" />
        </button>
      </span>
    </div>
  );
}

export function LastFailedInsertion({
  recovery,
}: {
  recovery: RecoveryControls;
}) {
  const titleId = useId();
  return (
    <section className="settings-section" aria-labelledby={titleId}>
      <div className="settings-group setting-row recovery-setting">
        <div>
          <h2 id={titleId}>Last failed insertion</h2>
          <p className="quiet section-note">
            Voice Type keeps this transcript in memory, not on disk.
          </p>
        </div>
        <div className="actions recovery-actions">
          <button
            disabled={!!recovery.pending}
            onClick={() => void recovery.copy(false)}
          >
            Copy
          </button>
          <button disabled={!!recovery.pending} onClick={recovery.openView}>
            View
          </button>
          <button
            disabled={!!recovery.pending}
            onClick={() => void recovery.clear()}
          >
            Clear
          </button>
        </div>
      </div>
    </section>
  );
}

export function RecoveryFeedback({
  feedback,
  onView,
}: {
  feedback: Feedback | undefined;
  onView?: () => void;
}) {
  return (
    <div className="recovery-feedback">
      {feedback === "copyFailed" && (
        <div role="alert" className="field-error">
          Could not copy the transcript.{" "}
          {onView ? (
            <button className="text-button" onClick={onView}>
              View transcript
            </button>
          ) : (
            "You can select and copy the text manually."
          )}
        </div>
      )}
      {feedback === "clearFailed" && (
        <div role="alert" className="field-error">
          Could not clear the transcript.
        </div>
      )}
      <div role="status">
        {feedback === "copied" ? "Transcript copied to clipboard." : ""}
      </div>
    </div>
  );
}

export function RecoveredTranscriptDialog({
  recovery,
}: {
  recovery: RecoveryControls;
}) {
  const { id, uncertain } = recovery;
  const [transcript, setTranscript] = useState<string>();
  const [loadFailed, setLoadFailed] = useState(false);
  const [allowUncertain, setAllowUncertain] = useState(false);
  const previousFocus = useRef(document.activeElement);

  useEffect(() => {
    let active = true;
    void api.recoveredTranscript(id).then(
      (text) => {
        if (active) setTranscript(text);
      },
      () => {
        if (active) setLoadFailed(true);
      },
    );
    return () => {
      active = false;
    };
  }, [id]);

  return (
    <Dialog.Root
      open
      onOpenChange={(open) => {
        if (!open) recovery.closeView();
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className="dialog-overlay" />
        <Dialog.Content
          className="dialog recovery-dialog"
          onCloseAutoFocus={(event) => {
            event.preventDefault();
            if (
              previousFocus.current instanceof HTMLElement &&
              previousFocus.current.isConnected
            )
              previousFocus.current.focus();
            else document.getElementById("main-content")?.focus();
          }}
        >
          <Dialog.Title>Recovered transcript</Dialog.Title>
          <Dialog.Description
            className={uncertain ? "recovery-warning" : "quiet"}
          >
            {uncertain
              ? "This transcript may already be in the target application. Check the target before pasting to avoid duplicate text."
              : "You can select this text to copy it manually."}
          </Dialog.Description>
          {loadFailed ? (
            <p className="field-error" role="alert">
              Could not load the transcript. Close this window and try View
              again.
            </p>
          ) : transcript === undefined ? (
            <p className="quiet" role="status">
              Loading transcript…
            </p>
          ) : (
            <textarea
              className="recovered-transcript"
              aria-label="Transcript"
              readOnly
              value={transcript}
              rows={7}
            />
          )}
          {uncertain && (
            <label className="recovery-consent">
              <input
                type="checkbox"
                checked={allowUncertain}
                onChange={(event) => setAllowUncertain(event.target.checked)}
              />
              I understand and still want to copy this transcript.
            </label>
          )}
          <RecoveryFeedback feedback={recovery.feedback} />
          <div className="dialog-actions">
            <Dialog.Close asChild>
              <button>Close</button>
            </Dialog.Close>
            <button
              className="primary"
              disabled={
                transcript === undefined ||
                !!recovery.pending ||
                (uncertain && !allowUncertain)
              }
              onClick={() => void recovery.copy(uncertain && allowUncertain)}
            >
              {recovery.pending === "copy" ? "Copying…" : "Copy transcript"}
            </button>
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
