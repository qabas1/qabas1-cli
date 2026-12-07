document.querySelectorAll('[data-copy]').forEach((button) => {
  button.addEventListener('click', async () => {
    const command = document.getElementById(button.dataset.copy);
    const status = document.getElementById('copy-status');
    try {
      await navigator.clipboard.writeText(command.textContent.trim());
      button.textContent = 'Copied';
      status.textContent = `${button.getAttribute('aria-label')} copied to clipboard.`;
      clearTimeout(button.copyResetTimer);
      button.copyResetTimer = setTimeout(() => { button.textContent = 'Copy'; }, 2000);
    } catch {
      status.textContent = 'Could not copy the command. Select the text and copy it manually.';
    }
  });
});
