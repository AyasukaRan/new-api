import { useEffect, useRef } from "react";

export function useSidebarInputAutoFocus({ autoFocus = false }: { autoFocus?: boolean } = {}) {
  const ref = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (autoFocus) ref.current?.focus();
  }, [autoFocus]);
  return ref;
}
