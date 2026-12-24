import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import '@/styles/global.scss';
import App from './App.tsx';
import {
  bootstrapLanguagePackRuntime,
  resolveInitialLanguageSync,
} from '@/i18n/runtime/bootstrap';

document.title = 'CPAMP';
document.documentElement.setAttribute('translate', 'no');
document.documentElement.classList.add('notranslate');

const mountApp = () => {
  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <App />
    </StrictMode>
  );
};

if (resolveInitialLanguageSync().needsAsyncHydration) {
  void bootstrapLanguagePackRuntime().finally(mountApp);
} else {
  void bootstrapLanguagePackRuntime();
  mountApp();
}
