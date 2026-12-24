import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import '@/styles/global.scss';
import App from './App.tsx';
import { bootstrapLanguagePackRuntime } from '@/i18n/runtime/bootstrap';

document.title = 'CPAMP';
document.documentElement.setAttribute('translate', 'no');
document.documentElement.classList.add('notranslate');
void bootstrapLanguagePackRuntime();
createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>
);
