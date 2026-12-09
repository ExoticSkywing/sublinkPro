import * as monaco from 'monaco-editor';
import EditorWorker from 'monaco-editor/editor/editor.worker?worker';
import JsonWorker from 'monaco-editor/language/json/json.worker?worker';
import TsWorker from 'monaco-editor/language/typescript/ts.worker?worker';

if (typeof self !== 'undefined') {
  self.MonacoEnvironment = {
    getWorker(_, label) {
      if (label === 'json') {
        return new JsonWorker();
      }
      if (label === 'typescript' || label === 'javascript') {
        return new TsWorker();
      }
      return new EditorWorker();
    }
  };
}

let currentMonaco = monaco;

const loader = {
  config(globalConfig = {}) {
    if (globalConfig.monaco) {
      currentMonaco = globalConfig.monaco;
    }
  },
  init() {
    const promise = Promise.resolve(currentMonaco);
    promise.cancel = () => {};
    return promise;
  },
  __getMonacoInstance() {
    return currentMonaco;
  }
};

loader.config({ monaco });

export { monaco, loader };
export default loader;
