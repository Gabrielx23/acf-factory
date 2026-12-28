import { useId, useState } from "react";

export interface HelpTooltipProps {
  label: string;
  text: string;
}

export function HelpTooltip({ label, text }: HelpTooltipProps) {
  const tipId = useId();
  const [pinned, setPinned] = useState(false);
  const [hovered, setHovered] = useState(false);
  const open = pinned || hovered;

  return (
    <span
      className="acf-help"
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
          setPinned(false);
          setHovered(false);
        }
      }}
    >
      <button
        type="button"
        className="acf-help__btn"
        aria-label={`Help: ${label}`}
        aria-expanded={open}
        aria-describedby={open ? tipId : undefined}
        onClick={(e) => {
          e.preventDefault();
          e.stopPropagation();
          setPinned((v) => !v);
        }}
        onFocus={() => setHovered(true)}
        onKeyDown={(e) => {
          if (e.key === "Escape") {
            setPinned(false);
            setHovered(false);
          }
        }}
      >
        ?
      </button>
      {open ? (
        <span id={tipId} role="tooltip" className="acf-help__tip">
          {text}
        </span>
      ) : null}
    </span>
  );
}

export interface FieldLabelProps {
  htmlFor: string;
  label: string;
  help: string;
}

export function FieldLabel({ htmlFor, label, help }: FieldLabelProps) {
  return (
    <div className="acf-field__head">
      <label htmlFor={htmlFor} className="acf-label">
        {label}
      </label>
      <HelpTooltip label={label} text={help} />
    </div>
  );
}
