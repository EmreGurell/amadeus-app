import { useState, type ReactNode } from "react";
import "./composer-beam.css";

/** Frames the composer and, while `active`, circles it with a light (see composer-beam.css). The light fades out when
 *  the turn ends and then leaves the page, so an idle chat animates nothing. */
export function ComposerBeam({ active, children }: { active: boolean; children: ReactNode }) {
  const [shown, setShown] = useState(active);
  if (active && !shown) setShown(true);
  return <div className="composer-beam w-full">
    {children}
    {shown && <div aria-hidden="true" data-composer-beam={active ? "active" : "fading"} className="composer-beam-light"
      onAnimationEnd={(event) => { if (!active && event.target === event.currentTarget) setShown(false); }}>
      <div className="composer-beam-inner"><div className="composer-beam-spin"><div className="composer-beam-still" /></div></div>
      <div className="composer-beam-stroke"><div className="composer-beam-spin">
        <div className="composer-beam-still" /><div className="composer-beam-arc" />
      </div></div>
      <div className="composer-beam-bloom"><div className="composer-beam-blur"><div className="composer-beam-spin" /></div></div>
    </div>}
  </div>;
}
