import '@testing-library/jest-dom/vitest';
import { cleanup } from '@testing-library/react';
import { resetDefaults } from './render';

afterEach(() => {
  cleanup();
  sessionStorage.clear();
  vi.unstubAllGlobals();
  resetDefaults();
});

// jsdom has <dialog> but not showModal/close (jsdom 30): enough of them for
// the native dialogs the IAM screens use (IAM M4.3).
if (!HTMLDialogElement.prototype.showModal) {
  HTMLDialogElement.prototype.showModal = function (this: HTMLDialogElement) {
    this.open = true;
  };
  HTMLDialogElement.prototype.close = function (this: HTMLDialogElement) {
    this.open = false;
    this.dispatchEvent(new Event('close'));
  };
}
