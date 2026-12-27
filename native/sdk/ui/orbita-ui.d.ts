/** Orbita UI SDK v1. Main adds it to every page of a plugin as `window.orbita`;
 *  nothing has to be bundled. Copy this file next to your sources for types.
 *  Guide: docs/plugins.md */
export {};

declare global {
  const orbita: Orbita;
  interface Window {
    orbita: Orbita;
  }

  interface Orbita {
    readonly version: 1;
    /** Resolves when the panel has answered; calls made earlier wait for it. */
    readonly ready: Promise<OrbitaContext>;
    readonly context: OrbitaContext | null;
    /** `look`: the theme has changed. `close`: the page is being closed. */
    on(event: 'look', listener: (look: OrbitaLook) => void): () => void;
    on(event: 'close', listener: () => void): () => void;
    readonly files: {
      /** The person chooses in a dialog of Orbita. Empty when they did not.
       *  `multiple`: up to 100 files; folders are chosen one at a time.
       *  Permission files.read.selected. */
      pick(options?: { title?: string; types?: string[]; folder?: boolean; multiple?: boolean }): Promise<OrbitaFile[]>;
      /** The person chooses or drops files of their computer in a dialog of
       *  Orbita. They go to "Плагины/NAME OF THE PLUGIN/Загрузки"; resolves when
       *  all are stored, without those the person cancelled. Needs orbita >=1.12.0
       *  and the permission files.read.selected. */
      upload(options?: { title?: string; types?: string[]; multiple?: boolean }): Promise<OrbitaFile[]>;
      info(ids: string | string[]): Promise<OrbitaFile[]>;
      /** Files and folders the person has left to the plugin for later pages, by
       *  a mark in the dialogs of `pick` and `upload`. Without those that are
       *  gone or replaced. Needs orbita >=1.12.0. */
      granted(): Promise<OrbitaFile[]>;
      /** Gives them back. Needs orbita >=1.12.0. */
      forget(ids: string | string[]): Promise<true>;
      /** Files of a chosen folder, up to 1000. */
      list(folder: string): Promise<{ files: OrbitaFile[]; more: boolean }>;
      /** Up to 1 MiB from an offset. */
      read(id: string, offset?: number, length?: number): Promise<{ bytes: Uint8Array; offset: number; size: number }>;
      text(id: string, most?: number): Promise<string>;
      /** An address for <img>, <video> and <audio>, with ranges. */
      url(id: string): Promise<string>;
      /** Saves to "Плагины/NAME OF THE PLUGIN", up to 16 MiB. Permission files.write.outputs. */
      save(name: string, data: string | ArrayBuffer | Uint8Array): Promise<OrbitaFile>;
      /** Offers the file to the person as a download. */
      download(id: string): Promise<void>;
    };
    readonly tools: {
      /** Starts a tool of this plugin. Files in params must have been chosen or
       *  made by the plugin. Permission tasks.submit. */
      run(tool: string, params?: Record<string, unknown>, options?: { name?: string; requestId?: string }): Promise<{ id: string; kind: 'task' | 'chain' }>;
      /** Starts up to 100 runs after one question to the person, beside the 30
       *  runs a minute. A run that could not start is `{ error }` in its place.
       *  Needs orbita >=1.12.0. */
      runMany(items: { tool: string; params?: Record<string, unknown>; name?: string; requestId?: string }[]): Promise<({ id: string; kind: 'task' | 'chain'; error?: undefined } | { error: OrbitaError })[]>;
      /** Programs the tools need and on how many devices they are. Needs orbita
       *  >=1.12.0 and the permission tasks.submit. */
      requirements(): Promise<OrbitaRequirement[]>;
    };
    /** Runs of this plugin started by this person. Permission tasks.read. */
    readonly runs: {
      get(id: string): Promise<OrbitaRun>;
      /** The newest first. For the next ones pass the last run as `before`; the
       *  limit is 50 by default and 200 at most (orbita >=1.12.0). */
      list(options?: { before?: OrbitaRun | null; limit?: number }): Promise<OrbitaRun[]>;
      log(id: string): Promise<{ lines: { time: number; stream: 'out' | 'err' | 'sys'; text: string }[]; more: boolean }>;
      /** Permission tasks.cancel. */
      cancel(id: string): Promise<true>;
      watch(id: string, listener: (run: OrbitaRun) => void): () => void;
      /** Resolves with a run that is done, rejects when it failed or was cancelled. */
      wait(id: string, listener?: (run: OrbitaRun) => void): Promise<OrbitaRun>;
    };
    /** Values of this person: 64 KiB each, 100 keys, 256 KiB. Permission settings.store. */
    readonly store: {
      get<T = unknown>(key: string): Promise<T | null>;
      set(key: string, value: unknown): Promise<true>;
      remove(key: string): Promise<true>;
      keys(): Promise<string[]>;
    };
    readonly ui: {
      toast(text: string): Promise<true>;
      confirm(title: string, text?: string, action?: string): Promise<boolean>;
      /** Opens the usual form of a tool with answers filled in. */
      openTool(tool: string, params?: Record<string, unknown>): Promise<true>;
      /** Opens another page of the plugin in a dialog; resolves with its result. */
      openDialog<T = unknown>(page: string, data?: unknown): Promise<T | null>;
      closeDialog(result?: unknown): Promise<true>;
      /** Shows the programs with their devices; an administrator can install
       *  them there. With `tool` only that program. Resolves when it is closed.
       *  Needs orbita >=1.12.0. */
      openRequirements(tool?: string): Promise<true>;
      /** Height of the frame in pixels, 200 to 20000. */
      resize(height: number): Promise<true>;
      /** Keeps the frame as tall as the page; returns how to stop. Do not size
       *  the page itself in vh. Needs orbita >=1.12.0. */
      autoHeight(): () => void;
      /** Scrolls the panel to a height of the page, in pixels from its top.
       *  Needs orbita >=1.12.0. */
      scrollTo(y?: number): Promise<true>;
    };
  }

  interface OrbitaContext {
    api: 1;
    plugin: { id: string; name: string; version: string };
    page: string;
    user: { name: string };
    permissions: string[];
    tools: { id: string; name: string; description: string; kind: 'task' | 'chain'; params: unknown[] | null }[];
    /** Values of `settings` in plugin.yaml, set by an administrator. */
    settings: Record<string, unknown> | null;
    /** What the page was opened with from the menu of a file. */
    files: OrbitaFile[];
    /** What openDialog passed. */
    data: unknown;
    look: OrbitaLook;
  }
  interface OrbitaLook {
    theme: 'light' | 'dark';
    /** Language of the browser, e.g. "ru" or "en-US". */
    locale: string;
    /** Also set as CSS variables: --orbita-text, --orbita-surface, … */
    colors: Record<'text' | 'muted' | 'surface' | 'background' | 'line' | 'well' | 'accent' | 'accent-text' | 'accent-soft' | 'ok' | 'warn' | 'bad', string>;
  }
  interface OrbitaRequirement {
    /** The name as in environment.tools and what is wanted, e.g. "ffmpeg>=5". */
    tool: string;
    title: string;
    want: string;
    homepage?: string;
    /** Only what `purpose` names needs it. */
    optional: boolean;
    purpose?: string;
    /** Devices the person may use, and those of them that have it. */
    devices: number;
    found: number;
    /** Devices the plugin offers a file for; those installing it; those that failed. */
    installable: number;
    preparing: number;
    failed: number;
    /** The person may agree to an installation. */
    canInstall: boolean;
  }
  interface OrbitaFile {
    /** ID of a file, or "folder:PATH". */
    id: string;
    name: string;
    path?: string;
    size: number;
    folder?: boolean;
    type?: string;
    modified?: number;
  }
  interface OrbitaRun {
    id: string;
    kind: 'task' | 'chain';
    name: string;
    tool: string;
    version: number;
    state: 'pending' | 'running' | 'done' | 'failed' | 'cancelled';
    progress?: number;
    step?: string;
    message?: string;
    metrics?: Record<string, number>;
    error?: string;
    /** The first 64 KiB; `cut` tells that there is more. */
    output?: string;
    cut?: boolean;
    files?: OrbitaFile[];
    created: number;
    finished?: number;
    /** Of a group. `step`, `message` and `metrics` above are then of its running
     *  parts: the most common step, the first message, sums of the numbers. */
    parts?: { total: number; done: number; running: number; failed: number };
    /** Up to 50 parts running now (orbita >=1.12.0). */
    live?: { part: string; progress?: number; step?: string; message?: string; metrics?: Record<string, number> }[];
    stages?: { id: string; name?: string; state: string; error?: string }[];
  }
  interface OrbitaError extends Error {
    /** forbidden, busy, closed, cancelled, invalid or error. */
    code: string;
    fields: { field: string; message: string }[];
  }
}
