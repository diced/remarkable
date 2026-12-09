import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './app/App';
import './styles/theme.css';
import './viewer/viewer.css';

const root = document.getElementById('root');
if (!root) throw new Error('Missing reader root');
createRoot(root).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
