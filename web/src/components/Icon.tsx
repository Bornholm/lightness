// The icons of the application: decorative, on a 24 px grid, stroked with
// the color of the text. The control that holds one carries the name.

const PATHS = {
  chat: <path d="M4 5h16v11H9l-5 4z" />,
  files: (
    <>
      <path d="M6 3h8l4 4v14H6z" />
      <path d="M14 3v4h4" />
    </>
  ),
  terminal: (
    <>
      <path d="M3 5h18v14H3z" />
      <path d="M7 10l3 2-3 2M12 15h5" />
    </>
  ),
  extensions: (
    <>
      <path d="M4 4h7v7H4zM13 13h7v7h-7zM4 13h7v7H4z" />
      <path d="M16.5 4v6M13.5 7h6" />
    </>
  ),
  // Sliders, not a cog: a cog drawn this small reads as the sun of the theme switch.
  sliders: (
    <>
      <path d="M4 6h9M17 6h3M4 12h3M11 12h9M4 18h11M19 18h1" />
      <circle cx="15" cy="6" r="2" />
      <circle cx="9" cy="12" r="2" />
      <circle cx="17" cy="18" r="2" />
    </>
  ),
  home: <path d="M4 11l8-7 8 7v9h-5v-6H9v6H4z" />,
  send: <path d="M4 12l16-8-6 16-3-6z" />,
  // A full square: the stop of a player.
  stop: <rect x="6" y="6" width="12" height="12" rx="1.5" fill="currentColor" stroke="none" />,
  // An open circle, turned by its holder while something stops.
  spinner: <path d="M12 3a9 9 0 1 0 9 9" />,
  // An arrow that leaves a frame, to the left.
  logout: <path d="M14 4h5v16h-5M10 8l-4 4 4 4M6 12h10" />,
  chevron: <path d="M9 6l6 6-6 6" />,
  back: <path d="M15 6l-6 6 6 6" />,
  close: <path d="M6 6l12 12M18 6L6 18" />,
  sun: (
    <>
      <circle cx="12" cy="12" r="4" />
      <path d="M12 2v3M12 19v3M2 12h3M19 12h3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M4.9 19.1l2.1-2.1M17 7l2.1-2.1" />
    </>
  ),
  moon: <path d="M20 14A8 8 0 0 1 10 4a8 8 0 1 0 10 10z" />,
  plus: <path d="M12 5v14M5 12h14" />,
  folder: <path d="M3 6h7l2 2h9v11H3z" />,
  folderPlus: (
    <>
      <path d="M3 6h7l2 2h9v11H3z" />
      <path d="M12 11v5M9.5 13.5h5" />
    </>
  ),
  upload: <path d="M12 16V5M7 9l5-5 5 5M5 20h14" />,
  download: <path d="M12 4v11M7 11l5 5 5-5M5 20h14" />,
  more: (
    <>
      <circle cx="6" cy="12" r="1" />
      <circle cx="12" cy="12" r="1" />
      <circle cx="18" cy="12" r="1" />
    </>
  ),
  sync: <path d="M20 7h-9a6 6 0 0 0-6 6M16 3l4 4-4 4M4 17h9a6 6 0 0 0 6-6M8 21l-4-4 4-4" />,
  up: <path d="M6 15l6-6 6 6" />,
  down: <path d="M6 9l6 6 6-6" />,
  help: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="M9.5 9.5a2.5 2.5 0 1 1 3.6 2.2c-.7.4-1.1.9-1.1 1.8M12 16.6v.1" />
    </>
  ),
  // A tick: a call that went well.
  check: <path d="M5 12l5 5 9-10" />,
  // A pencil, to change a message.
  pencil: <path d="M4 20l1-5L16 4l4 4L9 19zM14 6l4 4" />,
  // The return key: a line runs.
  enter: <path d="M19 5v6a3 3 0 0 1-3 3H6M10 10l-4 4 4 4" />,
} as const;

export type IconName = keyof typeof PATHS;

export function Icon({ name, size = 16 }: { name: IconName; size?: number }) {
  return (
    <svg
      class="icon"
      aria-hidden="true"
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="1.6"
      stroke-linecap="round"
      stroke-linejoin="round"
    >
      {PATHS[name]}
    </svg>
  );
}
