/// <reference types="vite/client" />

declare const __PANEL_LITE__: boolean;

declare module 'virtual:license-notices' {
  export interface LicenseNoticeFileRef {
    path: string;
    textIndex: number;
  }

  export interface LicenseNoticePackage {
    name: string;
    version: string;
    licenseExpression: string;
    files: LicenseNoticeFileRef[];
  }

  export interface LicenseNoticesBundle {
    schemaVersion: 1;
    license: string;
    texts: string[];
    packages: LicenseNoticePackage[];
  }

  const bundle: LicenseNoticesBundle;
  export default bundle;
}
