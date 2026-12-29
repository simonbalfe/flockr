import { useState, type SetStateAction } from "react";

export function useRecipientState<T>(id: string, initial: T) {
  const [values, setValues] = useState<Record<string, T>>({});
  const update = (action: SetStateAction<T>, recipient = id) => {
    setValues((prev) => ({
      ...prev,
      [recipient]: typeof action === "function"
        ? (action as (value: T) => T)(prev[recipient] ?? initial)
        : action,
    }));
  };
  return [values[id] ?? initial, update] as const;
}
