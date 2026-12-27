import { useEffect, useState } from "react";
import { prefersReducedMotion, watchReducedMotion } from "@/lib/general-preferences";
export function useReducedAppMotion() {
  const [reduced, setReduced] = useState(prefersReducedMotion);
  useEffect(() => watchReducedMotion(setReduced), []);
  return reduced;
}
