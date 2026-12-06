import { Button } from "@base-ui/react/button";
import { Dialog } from "@base-ui/react/dialog";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import {
  AlertCircle,
  CircleCheck,
  CircleDot,
  LoaderCircle,
  X,
} from "lucide-react";
import { cloneElement, useId, useRef, useState } from "react";
import type { FormEvent, ReactElement, ReactNode } from "react";
import { APIError, postOperation } from "./api";
import type { OperationInput } from "./api";
import { actionLabel, powerLabel, stateLabel } from "./format";
import type { Operation } from "./types";

export { Button };

export function ErrorMessage({ error }: { error: unknown }) {
  if (!error) return null;
  return (
    <p className="notice error" role="alert">
      <AlertCircle size={17} />
      {error instanceof Error ? error.message : "処理に失敗しました"}
    </p>
  );
}

export function Loading({ label = "読み込み中" }: { label?: string }) {
  return (
    <div className="blank">
      <LoaderCircle size={21} className="spinner" />
      <span role="status">{label}</span>
    </div>
  );
}

export function Blank({ children }: { children: ReactNode }) {
  return <div className="blank">{children}</div>;
}

export function Badge({
  state,
  type = "power",
}: {
  state: string;
  type?: "power" | "operation";
}) {
  const labels = type === "power" ? powerLabel : stateLabel;
  const Icon =
    state === "succeeded"
      ? CircleCheck
      : state === "failed"
        ? AlertCircle
        : CircleDot;
  const tone =
    ["succeeded", "running"].includes(state) &&
    !(state === "running" && type === "operation")
      ? "green"
      : ["failed", "unavailable"].includes(state)
        ? "red"
        : ["stopped"].includes(state)
          ? "neutral"
          : "amber";
  return (
    <span className={"badge " + tone}>
      <Icon size={13} />
      {labels[state] ?? state}
    </span>
  );
}

export function Field({
  label,
  children,
  hint,
}: {
  label: string;
  children: ReactElement<{ id?: string; "aria-describedby"?: string }>;
  hint?: string;
}) {
  const id = useId();
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      {cloneElement(children, {
        id,
        "aria-describedby": hint ? id + "-hint" : undefined,
      })}
      {hint && <small id={id + "-hint"}>{hint}</small>}
    </div>
  );
}

export function Modal({
  open,
  onChange,
  label,
  title,
  description,
  children,
  danger = false,
  disabled = false,
}: {
  open: boolean;
  onChange: (open: boolean) => void;
  label: ReactNode;
  title: string;
  description?: string;
  children: ReactNode;
  danger?: boolean;
  disabled?: boolean;
}) {
  return (
    <Dialog.Root open={open} onOpenChange={onChange}>
      <Dialog.Trigger
        className={danger ? "button danger-outline" : "button secondary"}
        disabled={disabled}
      >
        {label}
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Backdrop className="backdrop" />
        <Dialog.Popup className="dialog">
          <div className="dialog-head">
            <Dialog.Title>{title}</Dialog.Title>
            <Dialog.Close className="icon-button" aria-label="閉じる">
              <X size={18} />
            </Dialog.Close>
          </div>
          {description && (
            <Dialog.Description>{description}</Dialog.Description>
          )}
          {children}
        </Dialog.Popup>
      </Dialog.Portal>
    </Dialog.Root>
  );
}

export function useOperation(
  vmId?: number,
  onSuccess?: (op: Operation) => void,
) {
  const cache = useQueryClient();
  const keys = useRef(new Map<string, string>());
  const mutation = useMutation({
    mutationFn: async (data: OperationInput) => {
      const fingerprint = JSON.stringify([vmId, data]);
      const key = keys.current.get(fingerprint) ?? crypto.randomUUID();
      keys.current.set(fingerprint, key);
      try {
        const operation = await postOperation(data, key, vmId);
        keys.current.delete(fingerprint);
        return operation;
      } catch (error) {
        if (
          error instanceof APIError &&
          error.status >= 400 &&
          error.status < 500 &&
          error.code !== "request_failed"
        ) {
          keys.current.delete(fingerprint);
        }
        throw error;
      }
    },
    retry: (count, error) => count < 1 && error instanceof TypeError,
    onSuccess: (op) => {
      for (const key of ["vm", "vms", "operations", "me", "users"]) {
        void cache.invalidateQueries({ queryKey: [key] });
      }
      onSuccess?.(op);
    },
  });
  return mutation;
}

export function OperationDialog({
  action,
  vmId,
  label,
  title,
  description,
  danger,
  disabled,
  children,
  values,
  onAccepted,
}: {
  action: string;
  vmId?: number;
  label?: ReactNode;
  title?: string;
  description?: string;
  danger?: boolean;
  disabled?: boolean;
  children?: ReactNode;
  values?: (form: FormData) => OperationInput;
  onAccepted?: (op: Operation) => void;
}) {
  const [open, setOpen] = useState(false);
  const mutation = useOperation(vmId, (op) => {
    setOpen(false);
    onAccepted?.(op);
  });
  const name = title ?? actionLabel[action];
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    mutation.mutate({
      action,
      confirm: true,
      ...values?.(new FormData(event.currentTarget)),
    });
  }
  return (
    <Modal
      open={open}
      label={label ?? name}
      title={name}
      description={description}
      danger={danger}
      disabled={disabled}
      onChange={(value) => {
        if (!mutation.isPending) {
          mutation.reset();
          setOpen(value);
        }
      }}
    >
      <form onSubmit={submit}>
        {children}
        <ErrorMessage error={mutation.error} />
        <div className="dialog-actions">
          <Dialog.Close
            className="button secondary"
            disabled={mutation.isPending}
          >
            キャンセル
          </Dialog.Close>
          <Button
            type="submit"
            className={"button " + (danger ? "danger" : "primary")}
            disabled={mutation.isPending}
          >
            {mutation.isPending ? "送信中…" : "実行"}
          </Button>
        </div>
      </form>
    </Modal>
  );
}

export function Panel({
  title,
  action,
  children,
}: {
  title: string;
  action?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section className="panel">
      <header className="panel-head">
        <h2>{title}</h2>
        {action}
      </header>
      {children}
    </section>
  );
}
