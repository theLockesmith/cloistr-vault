import React from 'react';
import ReactDOM from 'react-dom/client';
import '@cloistr/ui/styles';
import './index.css';
import App from './App';
import { BrowserRouter } from 'react-router-dom';
import { Toaster } from 'react-hot-toast';
import { ThemeProvider } from '@cloistr/ui';

const root = ReactDOM.createRoot(
  document.getElementById('root') as HTMLElement
);

root.render(
  <React.StrictMode>
    <ThemeProvider defaultTheme="system">
      <BrowserRouter>
        <App />
        <Toaster
          // Below the 72 px header: over it, a notice hid Sign out and Settings,
          // for as long as the mouse rested on it.
          containerStyle={{ top: 80 }}
          position="top-right"
        />
      </BrowserRouter>
    </ThemeProvider>
  </React.StrictMode>
);