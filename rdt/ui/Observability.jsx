import React, { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { EmbeddedPlayground } from 'infimium/playground-ui/src/App.tsx';
import playgroundStyles from 'infimium/playground-ui/src/styles.css?raw';

const css = playgroundStyles.replace(/@import\s+["']tailwindcss["'];?/, '').replaceAll(':root', ':host') + `
  :host{display:block;min-width:0;max-width:100%;background:transparent;font-size:14px}
  .panel{min-width:0}
  .terminal-empty,.memory-entry p{white-space:normal;overflow-wrap:anywhere}
`;
export default function Observability({ view, project, theme }) {
  const host = useRef(null), [root, setRoot] = useState(null);
  useEffect(() => { setRoot(host.current.shadowRoot ?? host.current.attachShadow({ mode: 'open' })); }, []);
  return <div ref={host} data-observability-root data-theme={theme}>{root && createPortal(<><style>{css}</style><EmbeddedPlayground view={view} projectPath={project} theme={theme} token={sessionStorage.getItem('infimium-private-session') ?? ''}/></>, root)}</div>;
}
