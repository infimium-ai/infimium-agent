function onOpen(e) {
  return;
}

function doGet() {
  return ContentService.createTextOutput("ready");
}

const handler = (request) => {
  return request;
};

class GasService {}