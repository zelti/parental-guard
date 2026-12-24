// Si el navegador restaura la página desde su caché de ida y vuelta (por ejemplo, con «atrás»
// después de salir), se recarga para que el servidor vuelva a comprobar la sesión.
window.addEventListener("pageshow", function (event) {
  if (event.persisted) {
    window.location.reload();
  }
});
