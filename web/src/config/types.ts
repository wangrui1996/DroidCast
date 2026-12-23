export type RuntimeMode = 'production' | 'codeserver';

export interface RuntimeConfig {
  mode: RuntimeMode;
  basePath: string;
  apiBase: string;
}
