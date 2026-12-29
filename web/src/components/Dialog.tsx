import { useId, useLayoutEffect, useRef, type ReactNode } from "react";
import { X } from "lucide-react";
import { cn } from "../lib/utils";

export function Dialog({ title, onClose, busy = false, className, children }: {
  title: string;
  onClose: () => void;
  busy?: boolean;
  className?: string;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const id = useId();
  useLayoutEffect(() => {
    const dialog = ref.current!;
    dialog.showModal();
    const first = dialog.querySelector<HTMLElement>("[data-autofocus]") ?? dialog.querySelector<HTMLElement>("input:not([disabled]):not([type=hidden]), select:not([disabled]), textarea:not([disabled])");
    first?.focus();
    return () => dialog.close();
  }, []);
  return (
    <dialog
      ref={ref}
      aria-labelledby={id}
      aria-busy={busy}
      onCancel={(event) => {
        event.preventDefault();
        if (!busy) onClose();
      }}
      className={cn("m-auto w-[calc(100%-1.5rem)] max-w-lg max-h-[92dvh] overflow-y-auto rounded-xl bg-white text-sm text-zinc-900 shadow-xl backdrop:bg-zinc-950/35", className)}
    >
      <header className="sticky top-0 z-10 flex items-center justify-between gap-3 border-b border-zinc-200 bg-white py-2 pl-5 pr-2">
        <h2 id={id} className="min-w-0 font-semibold [overflow-wrap:anywhere]">{title}</h2>
        <button type="button" aria-label="Close" disabled={busy} onClick={onClose} className="grid size-10 shrink-0 place-items-center rounded-md text-zinc-600 hover:bg-zinc-100 disabled:opacity-40"><X size={17} /></button>
      </header>
      <div className="p-5">{children}</div>
    </dialog>
  );
}
