// Deposits files in a knowledge base, one after the other, with their
// progress. A page form could not carry them: page bodies are capped well
// under the size of a file. Each file goes in the body of its own request to
// the API, which bounds it.
(() => {
  "use strict";

  const form = document.querySelector("[data-knowledge-upload]");
  if (!form) {
    return;
  }

  const input = form.querySelector('input[type="file"]');
  const button = form.querySelector("button");
  const status = form.querySelector("[data-knowledge-progress]");

  const percent = (sent, total) => (total > 0 ? Math.floor((sent / total) * 100) : 100);

  const send = (file) =>
    new Promise((resolve) => {
      const xhr = new XMLHttpRequest();
      xhr.open("PUT", form.dataset.url + "?name=" + encodeURIComponent(file.name));
      xhr.setRequestHeader("X-CSRF-Token", form.dataset.csrf);
      xhr.setRequestHeader("Content-Type", "application/octet-stream");

      xhr.upload.addEventListener("progress", (event) => {
        if (event.lengthComputable) {
          status.textContent = `Envoi de ${file.name} : ${percent(event.loaded, event.total)} %`;
        }
      });

      xhr.addEventListener("load", () => {
        if (xhr.status >= 200 && xhr.status < 300) {
          resolve(null);
          return;
        }

        let message = `refus du serveur (${xhr.status})`;
        try {
          const body = JSON.parse(xhr.responseText);
          if (body && body.error && body.error.message) {
            message = body.error.message;
          }
        } catch {
          // The status says enough.
        }

        resolve(`${file.name} : ${message}`);
      });

      xhr.addEventListener("error", () => resolve(`${file.name} : la connexion a été coupée`));
      xhr.send(file);
    });

  form.addEventListener("submit", async (event) => {
    event.preventDefault();

    const files = Array.from(input.files || []);
    if (files.length === 0) {
      return;
    }

    button.disabled = true;
    input.disabled = true;

    const failures = [];
    for (const file of files) {
      const failure = await send(file);
      if (failure) {
        failures.push(failure);
      }
    }

    if (failures.length > 0) {
      const deposited = files.length - failures.length;
      status.textContent =
        "Non déposé : " +
        failures.join(" ; ") +
        (deposited > 0 ? `. ${deposited} autre(s) fichier(s) déposé(s) : actualisez la page pour les voir.` : "");
      button.disabled = false;
      input.disabled = false;
      input.value = "";
      return;
    }

    status.textContent = "Fichiers déposés. Leur indexation commence.";
    window.location.reload();
  });
})();
