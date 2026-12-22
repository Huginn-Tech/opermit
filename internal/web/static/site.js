try { if (localStorage.theme) document.documentElement.dataset.theme = localStorage.theme } catch (e) {}

document.addEventListener("click", function (e) {
  var root = document.documentElement, b = e.target.closest("[data-copy]");
  if (b) {
    navigator.clipboard.writeText(b.dataset.copy).then(function () {
      var icon = b.querySelector("use");
      icon.setAttribute("href", "#i-ok");
      setTimeout(function () { icon.setAttribute("href", "#i-copy") }, 1200);
    });
  } else if (e.target.closest(".theme")) {
    var dark = root.dataset.theme ? root.dataset.theme == "dark" : matchMedia("(prefers-color-scheme: dark)").matches;
    root.dataset.theme = dark ? "light" : "dark";
    try { localStorage.theme = root.dataset.theme } catch (e) {}
  }
});
