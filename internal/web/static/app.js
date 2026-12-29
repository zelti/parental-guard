// Si el navegador restaura la página desde su caché de ida y vuelta (por ejemplo, con «atrás»
// después de salir), se recarga para que el servidor vuelva a comprobar la sesión.
window.addEventListener("pageshow", function (event) {
  if (event.persisted) {
    window.location.reload();
  }
});

// Buscador de equipos del paso 3 del asistente: filtra la lista que el servidor dejó en la página
// y agrega equipos como pares de campos "ip"/"etiqueta". La validación de IP es solo una ayuda: manda la del servidor.
(function () {
  var root = document.getElementById("buscador-equipos");
  if (!root) {
    return;
  }
  var search = document.getElementById("buscar-equipo");
  var suggestions = document.getElementById("sugerencias");
  var chosen = document.getElementById("equipos-elegidos");
  var labelNew = document.getElementById("etiqueta-nueva");
  var addBtn = document.getElementById("agregar-ip");
  var errorBox = document.getElementById("error-equipo");
  var known = Array.prototype.map.call(document.querySelectorAll("#equipos-conocidos li"), function (li) {
    return { ip: li.dataset.ip, name: li.dataset.name, mac: li.dataset.mac };
  });
  var maxSuggestions = 8;
  var visible = [];

  function validIPv4(text) {
    var parts = text.split(".");
    return parts.length === 4 && parts.every(function (p) {
      return /^(0|[1-9][0-9]{0,2})$/.test(p) && Number(p) <= 255;
    });
  }

  function validIP(text) {
    if (text.indexOf(":") >= 0) {
      // Sin "::" una IPv6 tiene 7 dos puntos; así no se confunde con una MAC (5 dos puntos).
      var colons = text.split(":").length - 1;
      return /^[0-9a-fA-F:.]+$/.test(text) && /[0-9a-fA-F]/.test(text) && (text.indexOf("::") >= 0 ? colons <= 7 : colons === 7);
    }
    return validIPv4(text);
  }

  function showError(msg) {
    errorBox.textContent = msg;
    errorBox.hidden = !msg;
  }

  function chosenIPs() {
    return Array.prototype.map.call(chosen.querySelectorAll('input[name="ip"]'), function (i) {
      return i.value.toLowerCase();
    });
  }

  function addDevice(ip, label) {
    if (chosenIPs().indexOf(ip.toLowerCase()) >= 0) {
      showError("Ese equipo ya está en la lista");
      return false;
    }
    showError("");
    var row = document.createElement("div");
    row.className = "chosen-row";
    var hidden = document.createElement("input");
    hidden.type = "hidden";
    hidden.name = "ip";
    hidden.value = ip;
    var span = document.createElement("span");
    span.className = "chosen-ip";
    span.textContent = ip;
    var input = document.createElement("input");
    input.name = "etiqueta";
    input.value = label;
    input.placeholder = "Etiqueta (opcional)";
    input.maxLength = 60;
    input.setAttribute("aria-label", "Etiqueta de " + ip);
    var remove = document.createElement("button");
    remove.type = "button";
    remove.className = "btn btn-secondary quitar";
    remove.textContent = "Quitar";
    row.append(hidden, span, input, remove);
    chosen.appendChild(row);
    return true;
  }

  function clearSearch() {
    search.value = "";
    labelNew.value = "";
    renderSuggestions();
  }

  function pick(d) {
    if (addDevice(d.ip, d.name)) {
      clearSearch();
    }
  }

  function renderSuggestions() {
    var q = search.value.trim().toLowerCase();
    suggestions.replaceChildren();
    visible = [];
    if (q) {
      visible = known.filter(function (d) {
        return d.ip.toLowerCase().indexOf(q) >= 0 || d.name.toLowerCase().indexOf(q) >= 0;
      }).slice(0, maxSuggestions);
    }
    visible.forEach(function (d) {
      var li = document.createElement("li");
      var btn = document.createElement("button");
      btn.type = "button";
      btn.className = "suggestion";
      var strong = document.createElement("strong");
      strong.textContent = d.name || "(sin nombre)";
      var detail = document.createElement("span");
      detail.className = "muted";
      detail.textContent = d.ip + (d.mac ? " · " + d.mac : "");
      btn.append(strong, detail);
      btn.addEventListener("click", function () { pick(d); });
      li.appendChild(btn);
      suggestions.appendChild(li);
    });
    suggestions.hidden = visible.length === 0;
  }

  function addManual() {
    var text = search.value.trim();
    if (text === "") {
      showError("Escribe una IP válida");
      return;
    }
    if (!validIP(text)) {
      showError('"' + text + '" no es una IP válida');
      return;
    }
    if (addDevice(text, labelNew.value.trim())) {
      clearSearch();
    }
  }

  search.addEventListener("input", function () {
    showError("");
    renderSuggestions();
  });
  search.addEventListener("keydown", function (event) {
    if (event.key !== "Enter") {
      return;
    }
    event.preventDefault();
    if (visible.length === 1) {
      pick(visible[0]);
    } else {
      addManual();
    }
  });
  labelNew.addEventListener("keydown", function (event) {
    if (event.key === "Enter") {
      event.preventDefault();
      addManual();
    }
  });
  addBtn.addEventListener("click", addManual);
  chosen.addEventListener("click", function (event) {
    var btn = event.target.closest(".quitar");
    if (btn) {
      btn.closest(".chosen-row").remove();
      showError("");
    }
  });
})();
